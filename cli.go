package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

func runAddCLI(args []string) error {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	var quick bool
	var step, color, repeat string
	fs.BoolVar(&quick, "quick", false, "capture into Quick Wins (<=10m)")
	fs.BoolVar(&quick, "q", false, "shorthand for -quick")
	fs.StringVar(&step, "step", "", "optional first 2-minute micro-step")
	fs.StringVar(&step, "s", "", "shorthand for -step")
	fs.StringVar(&color, "color", "amber", "sticky colour (amber, cyan, emerald, violet, rose)")
	fs.StringVar(&color, "c", "amber", "shorthand for -color")
	fs.StringVar(&repeat, "repeat", "", "repeat schedule (daily, weekdays, weekly)")
	fs.StringVar(&repeat, "r", "", "shorthand for -repeat")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: taskcrumb add [flags] <title>\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	title := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if title == "" {
		fs.Usage()
		return fmt.Errorf("task title is required")
	}
	if !slices.Contains(colors, color) {
		return fmt.Errorf("unknown color %q (expected amber, cyan, emerald, violet, or rose)", color)
	}
	if repeat != "" && !slices.Contains(repeats, repeat) {
		return fmt.Errorf("unknown repeat %q (expected daily, weekdays, or weekly)", repeat)
	}
	status := "inbox"
	if quick {
		status = "quick"
	}
	payload := row{
		"title":  title,
		"color":  color,
		"status": status,
	}
	if s := strings.TrimSpace(step); s != "" {
		payload["steps"] = []any{s}
	}
	if repeat != "" {
		payload["repeat"] = repeat
	}

	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	var id int64
	if !cfg.memory() && cfg.port != 0 {
		address := "http://" + net.JoinHostPort(cfg.host, strconv.Itoa(cfg.port))
		if sameBoard(address, cfg) {
			id, err = addViaHTTP(address, payload)
			if err != nil {
				return err
			}
			fmt.Printf("#%d added (%s): %s\n", id, status, title)
			return nil
		}
	}

	id, err = addDirect(cfg, payload)
	if err != nil {
		return err
	}
	fmt.Printf("#%d added (%s): %s\n", id, status, title)
	return nil
}

func addViaHTTP(address string, payload row) (int64, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequest("POST", address+"/api/tasks", bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Task-Crumb", "1")
	client := http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if err != nil {
		return 0, err
	}
	var res struct {
		ID    int64  `json:"id"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return 0, fmt.Errorf("server returned %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusCreated {
		if res.Error != "" {
			return 0, errors.New(res.Error)
		}
		return 0, fmt.Errorf("server returned %d", resp.StatusCode)
	}
	return res.ID, nil
}

func addDirect(cfg config, payload row) (id int64, err error) {
	if !cfg.memory() {
		if err := os.MkdirAll(filepath.Dir(cfg.db), 0700); err != nil {
			return 0, err
		}
		parent, err := filepath.EvalSymlinks(filepath.Dir(cfg.db))
		if err != nil {
			return 0, err
		}
		cfg.db = filepath.Join(parent, filepath.Base(cfg.db))
		if resolved, err := filepath.EvalSymlinks(cfg.db); err == nil {
			cfg.db = resolved
		}
		lock := flock.New(cfg.db+".lock", flock.SetPermissions(0600))
		locked, err := lock.TryLock()
		if err != nil {
			return 0, err
		}
		if !locked {
			return 0, fmt.Errorf("database %s is already open in another Task Crumb process", cfg.db)
		}
		defer lock.Close()
	}
	s, err := openStore(cfg)
	if err != nil {
		return 0, err
	}
	defer s.Close()
	defer capture(&err)
	s.Lock()
	defer s.Unlock()
	s.tx(func() {
		res := s.create(payload, timestamp())
		id = res["id"].(int64)
	})
	if !cfg.memory() {
		_ = s.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	}
	return id, nil
}
