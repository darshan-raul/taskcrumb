package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gofrs/flock"
)

//go:embed static
var assets embed.FS

var version = "3.2.0"

type config struct {
	host          string
	port          int
	db, backupDir string
	keep          int
	verbose       bool
}

func (c config) memory() bool { return c.db == ":memory:" }
func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func setting(key, fallback string) string {
	return env("TASKCRUMB_"+key, fallback)
}

func loadConfig() (config, error) {
	cfg := config{host: setting("HOST", "127.0.0.1"), verbose: setting("VERBOSE", "0") == "1"}
	if cfg.host == "localhost" {
		cfg.host = "127.0.0.1"
	}
	if cfg.host != "127.0.0.1" && cfg.host != "::1" {
		return cfg, fmt.Errorf("TASKCRUMB_HOST must be a loopback address")
	}
	port, err := strconv.Atoi(setting("PORT", "47321"))
	if err != nil || port < 0 || port > 65535 {
		return cfg, fmt.Errorf("invalid TASKCRUMB_PORT")
	}
	cfg.port = port
	keep, err := strconv.Atoi(setting("BACKUP_KEEP", "14"))
	if err != nil {
		return cfg, fmt.Errorf("invalid TASKCRUMB_BACKUP_KEEP")
	}
	cfg.keep = max(1, keep)
	dir := setting("DATA_DIR", "")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return cfg, err
		}
		switch runtime.GOOS {
		case "windows":
			base := env("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
			dir = filepath.Join(base, "Task Crumb", "data")
		case "darwin":
			base := filepath.Join(home, "Library", "Application Support")
			dir = filepath.Join(base, "Task Crumb", "data")
		default:
			base := env("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
			dir = filepath.Join(base, "taskcrumb", "data")
		}
	}
	defaultDB := filepath.Join(dir, "taskcrumb.db")
	cfg.db = setting("DB", defaultDB)
	if !cfg.memory() {
		cfg.db, err = filepath.Abs(cfg.db)
		if err != nil {
			return cfg, err
		}
		cfg.backupDir, err = filepath.Abs(setting("BACKUP_DIR", filepath.Join(dir, "backups")))
	}
	return cfg, err
}

type apiError struct {
	code    int
	message string
}

func (e apiError) Error() string      { return e.message }
func reject(code int, message string) { check(apiError{code, message}) }
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
func readBody(w http.ResponseWriter, r *http.Request) []byte {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<20))
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		reject(413, "request body too large")
	}
	if err != nil {
		reject(400, "could not read request body")
	}
	return body
}
func jsonBody(w http.ResponseWriter, r *http.Request) row {
	raw := readBody(w, r)
	if len(raw) == 0 {
		return row{}
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		reject(400, "invalid JSON body")
	}
	obj, ok := value.(map[string]any)
	if !ok {
		reject(400, "JSON body must be an object")
	}
	return obj
}

const csp = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; font-src 'self'; connect-src 'self'; media-src 'self' blob:; " +
	"manifest-src 'self'; worker-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

func handler(ctx context.Context, s *store, port string, hub *eventHub) http.Handler {
	mux := http.NewServeMux()
	type action func(id int64, b row, now string) any
	api := func(method, route string, code int, fn action) {
		mux.HandleFunc(method+" /api/"+route, func(w http.ResponseWriter, r *http.Request) {
			var id int64
			if value := r.PathValue("id"); value != "" {
				if strings.IndexFunc(value, func(ch rune) bool { return ch < '0' || ch > '9' }) >= 0 {
					reject(404, "no such endpoint")
				}
				var err error
				id, err = strconv.ParseInt(value, 10, 64)
				if err != nil {
					reject(404, "no such endpoint")
				}
			}
			var b row
			if method != "GET" {
				b = jsonBody(w, r)
			}
			s.Lock()
			defer s.Unlock()
			var result any
			if method == "GET" {
				result = fn(id, b, timestamp())
			} else {
				s.tx(func() { result = fn(id, b, timestamp()) })
				hub.notify()
			}
			writeJSON(w, code, result)
		})
	}
	api("GET", "board", 200, func(_ int64, _ row, _ string) any { return s.board() })
	api("GET", "status", 200, func(_ int64, _ row, _ string) any { return s.status() })
	api("GET", "review", 200, func(_ int64, _ row, _ string) any { return s.review() })
	api("POST", "tasks", 201, func(_ int64, b row, now string) any { return s.create(b, now) })
	api("PATCH", "tasks/{id}", 200, func(id int64, b row, now string) any { s.editTask(id, b, now); return okResult })
	api("POST", "tasks/{id}/move", 200, func(id int64, b row, now string) any { return s.move(id, b, now) })
	api("POST", "tasks/{id}/surface", 200, func(id int64, _ row, now string) any { s.surfaceRoutine(id, now); return okResult })
	api("POST", "tasks/{id}/delete", 200, func(id int64, _ row, now string) any { s.deleteTask(id, now); return okResult })
	api("POST", "tasks/{id}/restore", 200, func(id int64, _ row, now string) any { s.restore(id, now); return okResult })
	api("POST", "tasks/archive-done", 200, func(_ int64, _ row, now string) any { return s.archive(now) })
	api("POST", "tasks/unarchive", 200, func(_ int64, b row, now string) any { s.unarchive(b, now); return okResult })
	api("POST", "tasks/trim-next", 200, func(_ int64, _ row, now string) any { return s.trim(now) })
	api("POST", "tasks/{id}/steps", 201, func(id int64, b row, now string) any { return s.insertStep(id, b, now) })
	api("PATCH", "steps/{id}", 200, func(id int64, b row, now string) any { return s.editStep(id, b, now) })
	api("POST", "steps/{id}/move", 200, func(id int64, b row, now string) any { s.moveStep(id, b, now); return okResult })
	api("DELETE", "steps/{id}", 200, func(id int64, _ row, now string) any { return s.deleteStep(id, now) })
	api("POST", "timelogs", 201, func(_ int64, b row, _ string) any { return s.timeLog(b) })
	api("PUT", "settings", 200, func(_ int64, b row, _ string) any { return s.updateSettings(b) })
	mux.HandleFunc("GET /api/history", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		scope := r.URL.Query().Get("scope")
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		s.Lock()
		defer s.Unlock()
		writeJSON(w, 200, s.history(q, scope, limit))
	})
	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		rc := http.NewResponseController(w)
		_, _ = io.WriteString(w, ": connected\n\n")
		_ = rc.Flush()
		ch, unsub := hub.subscribe()
		defer unsub()
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-ctx.Done():
				return
			case <-ch:
				_, _ = io.WriteString(w, "event: board\ndata: {}\n\n")
				_ = rc.Flush()
			case <-ticker.C:
				_, _ = io.WriteString(w, ": ping\n\n")
				_ = rc.Flush()
			}
		}
	})
	mux.HandleFunc("POST /api/backup", func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.memory() {
			reject(400, "in-memory database cannot be backed up")
		}
		s.Lock()
		defer s.Unlock()
		path := s.backup("manual")
		result := s.status()
		result["path"] = path
		writeJSON(w, 200, result)
	})
	mux.HandleFunc("GET /api/export", func(w http.ResponseWriter, r *http.Request) {
		file := func() string {
			s.Lock()
			defer s.Unlock()
			return s.snapshot(os.TempDir())
		}()
		defer os.Remove(file)
		data, err := os.Open(file)
		check(err)
		defer data.Close()
		name := fmt.Sprintf("taskcrumb-%s.sqlite", time.Now().Format(time.DateOnly))
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		w.Header().Set("Content-Type", "application/vnd.sqlite3")
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, name, time.Time{}, data)
	})
	mux.HandleFunc("POST /api/import", func(w http.ResponseWriter, r *http.Request) {
		raw := readBody(w, r)
		var res row
		func() {
			s.Lock()
			defer s.Unlock()
			res = s.importDB(raw)
		}()
		hub.notify()
		writeJSON(w, 200, res)
	})
	mux.HandleFunc("POST /api/sql", func(w http.ResponseWriter, r *http.Request) {
		sql := required(jsonBody(w, r), "sql", 20000)
		if s.cfg.memory() {
			s.Lock()
			defer s.Unlock()
		}
		result, err := s.console(r.Context(), sql)
		if err != nil {
			reject(400, err.Error())
		}
		writeJSON(w, 200, result)
	})
	static := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" && r.Method != "HEAD" {
			reject(405, "method not allowed")
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = "index.html"
		}
		if !fs.ValidPath(name) {
			reject(404, "not found")
		}
		data, err := assets.ReadFile("static/" + name)
		if err != nil {
			reject(404, "not found")
		}
		ext := path.Ext(name)
		if ext == ".html" {
			w.Header().Set("Content-Security-Policy", csp)
		}
		types := map[string]string{".js": "text/javascript; charset=utf-8", ".webmanifest": "application/manifest+json; charset=utf-8", ".woff2": "font/woff2", ".svg": "image/svg+xml; charset=utf-8"}
		mimeType := types[ext]
		if mimeType == "" {
			mimeType = mime.TypeByExtension(ext)
		}
		w.Header().Set("Content-Type", mimeType)
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		if r.Method != "HEAD" {
			_, _ = w.Write(data)
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if s.cfg.verbose {
			log.Printf("%s %s", r.Method, r.URL.Path)
		}
		var err error
		func() {
			defer capture(&err)
			host := strings.ToLower(r.Host)
			switch host {
			case "127.0.0.1:" + port, "localhost:" + port, "[::1]:" + port:
			default:
				reject(403, "forbidden host")
			}
			if strings.HasPrefix(r.URL.Path, "/api/") {
				if r.Method != "GET" && r.Method != "HEAD" {
					if r.Header.Get("X-Task-Crumb") != "1" {
						reject(403, "missing X-Task-Crumb header")
					}
					if origin := r.Header.Get("Origin"); origin != "" && !strings.EqualFold(origin, "http://"+host) {
						reject(403, "cross-origin request refused")
					}
				}
				if path.Clean(r.URL.Path) != r.URL.Path {
					reject(404, "no such endpoint")
				}
				h, pattern := mux.Handler(r)
				if pattern == "" {
					status := &methodProbe{header: make(http.Header)}
					h.ServeHTTP(status, r)
					if status.code == 405 {
						w.Header().Set("Allow", status.header.Get("Allow"))
						reject(405, "method not allowed")
					}
					reject(404, "no such endpoint")
				}
				mux.ServeHTTP(w, r)
				return
			}
			static(w, r)
		}()
		if err != nil {
			var api apiError
			if errors.As(err, &api) {
				writeJSON(w, api.code, row{"error": api.message})
				return
			}
			log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
			writeJSON(w, 500, row{"error": "internal error (see server log)"})
		}
	})
}

type methodProbe struct {
	header http.Header
	code   int
}

func (w *methodProbe) Header() http.Header         { return w.header }
func (w *methodProbe) WriteHeader(code int)        { w.code = code }
func (w *methodProbe) Write(b []byte) (int, error) { return len(b), nil }

// Run the native event loop in a child so it owns its main OS thread.
func windowProcess(ctx context.Context, address string) error {
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, binary, "--window-url", address)
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func sameBoard(address string, cfg config) bool {
	if cfg.memory() {
		return false
	}
	client := http.Client{Timeout: time.Second, Transport: &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(address + "/api/status")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var state struct {
		DBPath  string `json:"db_path"`
		Version string `json:"version"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&state) != nil || state.Version == "" {
		return false
	}
	a, err := os.Stat(cfg.db)
	if err != nil {
		return false
	}
	b, err := os.Stat(state.DBPath)
	return err == nil && os.SameFile(a, b)
}

func run(cfg config, noBrowser bool, view string) error {
	address := "http://" + net.JoinHostPort(cfg.host, strconv.Itoa(cfg.port))
	listener, err := net.Listen("tcp", net.JoinHostPort(cfg.host, strconv.Itoa(cfg.port)))
	if err != nil {
		if !noBrowser && sameBoard(address, cfg) {
			log.Printf("existing board at %s", address)
			return windowProcess(context.Background(), address+"/"+view)
		}
		return fmt.Errorf("cannot listen on %s: %w", address, err)
	}
	defer listener.Close()
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		return err
	}
	address = "http://" + net.JoinHostPort(cfg.host, port)
	if !cfg.memory() {
		if err := os.MkdirAll(filepath.Dir(cfg.db), 0700); err != nil {
			return err
		}
		parent, err := filepath.EvalSymlinks(filepath.Dir(cfg.db))
		if err != nil {
			return err
		}
		cfg.db = filepath.Join(parent, filepath.Base(cfg.db))
		if resolved, err := filepath.EvalSymlinks(cfg.db); err == nil {
			cfg.db = resolved
		}
		lock := flock.New(cfg.db+".lock", flock.SetPermissions(0600))
		locked, err := lock.TryLock()
		if err != nil {
			return err
		}
		if !locked {
			return fmt.Errorf("database %s is already open in another Task Crumb process", cfg.db)
		}
		defer lock.Close()
	}
	s, err := openStore(cfg)
	if err != nil {
		return err
	}
	defer s.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	backupsDone := make(chan struct{})
	if cfg.memory() {
		close(backupsDone)
	} else {
		go func() { defer close(backupsDone); s.backupLoop(ctx) }()
	}
	hub := newEventHub()
	server := http.Server{Handler: handler(ctx, s, port, hub), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 2 * time.Minute, IdleTimeout: 30 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	log.Printf("Task Crumb %s serving %s/ (database %s)", version, address, cfg.db)
	var closed chan error
	if !noBrowser {
		closed = make(chan error, 1)
		go func() { closed <- windowProcess(ctx, address+"/"+view) }()
	}
	select {
	case <-ctx.Done():
	case err = <-closed:
	case err = <-done:
	}
	timeout, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if shutdownErr := server.Shutdown(timeout); shutdownErr != nil {
		_ = server.Close()
		if err == nil {
			err = shutdownErr
		}
	}
	stop()
	<-backupsDone
	s.Lock()
	if !cfg.memory() {
		_ = s.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	}
	s.Unlock()
	return err
}

func main() {
	log.SetPrefix("taskcrumb: ")
	if len(os.Args) > 1 && os.Args[1] == "add" {
		if err := runAddCLI(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "mcp" {
		if err := runMCP(os.Stdin, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	noBrowser := flag.Bool("no-browser", false, "serve in the foreground without opening a browser")
	windowURL := flag.String("window-url", "", "open a desktop window for a running loopback board")
	showVersion := flag.Bool("version", false, "print the version")
	view := flag.String("view", "", "open timer or mindful view")
	flag.Parse()
	if *windowURL != "" {
		u, err := url.Parse(*windowURL)
		if err != nil || u.Scheme != "http" || u.User != nil || u.Port() == "" || (u.Hostname() != "127.0.0.1" && u.Hostname() != "::1") {
			log.Fatal("desktop window requires a local Task Crumb address")
		}
		if err := showWindow(u.String()); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *showVersion {
		fmt.Println(version)
		return
	}
	query := ""
	if *view != "" {
		if *view != "timer" && *view != "mindful" {
			log.Fatal("--view must be timer or mindful")
		}
		query = "?" + url.QueryEscape(*view) + "=1"
	}
	cfg, err := loadConfig()
	if err == nil {
		err = run(cfg, *noBrowser, query)
	}
	if err != nil {
		log.Fatal(err)
	}
}
