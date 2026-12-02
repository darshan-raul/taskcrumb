package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	sqlite "github.com/ncruces/go-sqlite3"
)

func newTestStore(t *testing.T) *store {
	t.Helper()
	s, err := openStore(config{host: "127.0.0.1", db: ":memory:", keep: 14})
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func doReq(t *testing.T, h http.Handler, method, target, host, origin string, headers map[string]string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if raw, ok := body.([]byte); ok {
			buf.Write(raw)
		} else if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, target, &buf)
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestMigrationFromV1ToV3(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "taskcrumb.db")
	backupDir := filepath.Join(dir, "backups")

	conn, err := sqlite.Open(fileURI(dbPath))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	script, err := fs.ReadFile(migrations, "schema/1.sql")
	if err != nil {
		t.Fatalf("read schema/1.sql: %v", err)
	}
	if err := conn.Exec(string(script)); err != nil {
		t.Fatalf("exec schema/1.sql: %v", err)
	}
	if err := conn.Exec("INSERT INTO tasks(title,status,color,position,created_at,updated_at,status_changed_at) VALUES('legacy task','inbox','amber',0,'2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z')"); err != nil {
		t.Fatalf("insert v1 task: %v", err)
	}
	if err := conn.Exec("PRAGMA user_version=1"); err != nil {
		t.Fatalf("set user_version=1: %v", err)
	}
	_ = conn.Close()

	s, err := openStore(config{host: "127.0.0.1", db: dbPath, backupDir: backupDir, keep: 14})
	if err != nil {
		t.Fatalf("openStore migration: %v", err)
	}
	defer s.Close()

	if ver := s.one("PRAGMA user_version").(int64); ver != 3 {
		t.Fatalf("expected user_version=3, got %d", ver)
	}
	if count := len(s.backups()); count != 1 {
		t.Fatalf("expected 1 pre-migrate backup, got %d", count)
	}
	cols := map[string]bool{}
	for _, r := range s.query("PRAGMA table_info(tasks)") {
		cols[textValue(r["name"])] = true
	}
	for _, col := range []string{"repeat", "repeat_target", "available_on"} {
		if !cols[col] {
			t.Fatalf("missing migrated column %q", col)
		}
	}
	if got := textValue(s.one("SELECT title FROM tasks WHERE title='legacy task'")); got != "legacy task" {
		t.Fatalf("legacy task missing after migration")
	}
}

func TestSingleInFlightAndUnarchiveGuard(t *testing.T) {
	s := newTestStore(t)
	now := timestamp()
	var id1, id2 int64
	s.tx(func() {
		id1 = s.create(row{"title": "First focus"}, now)["id"].(int64)
		id2 = s.create(row{"title": "Second focus"}, now)["id"].(int64)
		s.move(id1, row{"status": "focus"}, now)
		res := s.move(id2, row{"status": "focus"}, now)
		bumped := res["bumped"].([]int64)
		if len(bumped) != 1 || bumped[0] != id1 {
			t.Fatalf("expected id1=%d bumped, got %v", id1, bumped)
		}
		if got := s.task(id1)["status"]; got != "next" {
			t.Fatalf("expected bumped task in next, got %v", got)
		}
		// Unarchiving a non-archived or missing ID should not emit bogus events.
		beforeEvents := s.one("SELECT COUNT(*) FROM task_events WHERE event='unarchived'").(int64)
		s.unarchive(row{"ids": []any{float64(id1), float64(99999)}}, now)
		afterEvents := s.one("SELECT COUNT(*) FROM task_events WHERE event='unarchived'").(int64)
		if afterEvents != beforeEvents {
			t.Fatalf("expected no unarchived events for non-archived IDs, got %d -> %d", beforeEvents, afterEvents)
		}
	})
}

func TestNextAvailableDate(t *testing.T) {
	if got := nextAvailableDate("2026-12-04", "weekdays"); got != "2026-12-07" { // Friday -> Monday
		t.Fatalf("friday weekdays: expected 2026-12-07, got %s", got)
	}
	if got := nextAvailableDate("2026-12-05", "weekdays"); got != "2026-12-07" { // Saturday -> Monday
		t.Fatalf("saturday weekdays: expected 2026-12-07, got %s", got)
	}
	if got := nextAvailableDate("2026-12-03", "daily"); got != "2026-12-04" {
		t.Fatalf("daily: expected 2026-12-04, got %s", got)
	}
	if got := nextAvailableDate("2026-12-03", "weekly"); got != "2026-12-10" {
		t.Fatalf("weekly: expected 2026-12-10, got %s", got)
	}
}

func TestRecurringRoutineLifecycle(t *testing.T) {
	s := newTestStore(t)
	now := timestamp()
	var id, spawnedID int64
	s.tx(func() {
		id = s.create(row{
			"title":  "Take meds",
			"status": "quick",
			"repeat": "daily",
			"steps":  []any{"Glass of water"},
		}, now)["id"].(int64)
		res := s.move(id, row{"status": "done"}, now)
		sid, ok := res["spawned_id"].(int64)
		if !ok || sid == 0 {
			t.Fatalf("expected spawned_id, got %v", res)
		}
		spawnedID = sid
		if res["repeat_target"] != "quick" {
			t.Fatalf("expected repeat_target=quick, got %v", res["repeat_target"])
		}
		if s.task(id)["repeat"] != nil {
			t.Fatalf("expected repeat cleared on completed task")
		}
	})

	b := s.board()
	for _, task := range b["tasks"].([]row) {
		if task["id"].(int64) == spawnedID {
			t.Fatalf("upcoming routine #%d should not be in live tasks yet", spawnedID)
		}
	}
	upcoming := b["upcoming"].([]row)
	if len(upcoming) != 1 || upcoming[0]["id"].(int64) != spawnedID {
		t.Fatalf("expected spawned routine #%d in upcoming, got %v", spawnedID, upcoming)
	}
	steps := upcoming[0]["steps"].([]row)
	if len(steps) != 1 || steps[0]["is_done"].(int64) != 0 {
		t.Fatalf("expected cloned unchecked micro-step, got %v", steps)
	}

	// Bring forward manually.
	s.tx(func() { s.surfaceRoutine(spawnedID, timestamp()) })
	b2 := s.board()
	if len(b2["upcoming"].([]row)) != 0 {
		t.Fatalf("expected upcoming empty after surfaceRoutine")
	}
	found := false
	for _, task := range b2["tasks"].([]row) {
		if task["id"].(int64) == spawnedID {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected surfaced routine in live tasks")
	}

	// Also verify auto-surface when available_on <= today.
	s.tx(func() {
		s.exec("UPDATE tasks SET available_on=date('now','localtime','-1 day') WHERE id=?", spawnedID)
	})
	b3 := s.board()
	if len(b3["surfaced"].([]row)) != 1 {
		t.Fatalf("expected due routine to auto-surface on board()")
	}
}

func TestReviewAndHistoryEndpoints(t *testing.T) {
	s := newTestStore(t)
	h := handler(context.Background(), s, "47321", newEventHub())
	hdr := map[string]string{"X-Task-Crumb": "1", "Content-Type": "application/json"}

	// Create tasks, complete + archive one, leave one done, keep one in next.
	rec1 := doReq(t, h, "POST", "/api/tasks", "127.0.0.1:47321", "", hdr, row{
		"title": "Pay rent %_special",
		"steps": []any{"Open bank app"},
	})
	if rec1.Code != 201 {
		t.Fatalf("create1 status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	var c1 struct{ ID int64 }
	_ = json.Unmarshal(rec1.Body.Bytes(), &c1)
	doReq(t, h, "POST", "/api/tasks/"+itoa(c1.ID)+"/move", "127.0.0.1:47321", "", hdr, row{"status": "done"})
	doReq(t, h, "POST", "/api/tasks/archive-done", "127.0.0.1:47321", "", hdr, row{})

	rec2 := doReq(t, h, "POST", "/api/tasks", "127.0.0.1:47321", "", hdr, row{
		"title": "Write tests",
		"steps": []any{"Run go test"},
	})
	var c2 struct{ ID int64 }
	_ = json.Unmarshal(rec2.Body.Bytes(), &c2)
	doReq(t, h, "POST", "/api/tasks/"+itoa(c2.ID)+"/move", "127.0.0.1:47321", "", hdr, row{"status": "next"})

	// Check /api/review
	rev := doReq(t, h, "GET", "/api/review", "127.0.0.1:47321", "", nil, nil)
	if rev.Code != 200 {
		t.Fatalf("review status=%d", rev.Code)
	}
	var revBody struct {
		CompletedToday []row `json:"completed_today"`
		Candidates     []row `json:"candidates"`
	}
	_ = json.Unmarshal(rev.Body.Bytes(), &revBody)
	if len(revBody.CompletedToday) < 1 {
		t.Fatalf("expected at least 1 completed_today, got %v", revBody.CompletedToday)
	}
	if len(revBody.Candidates) == 0 {
		t.Fatalf("expected candidates in review")
	}

	// Check /api/history searching by escaped wildcard and by micro-step text.
	hist1 := doReq(t, h, "GET", "/api/history?scope=archived&q=%25_special", "127.0.0.1:47321", "", nil, nil)
	if hist1.Code != 200 {
		t.Fatalf("history1 status=%d", hist1.Code)
	}
	var h1 struct {
		Tasks []row `json:"tasks"`
		Total int   `json:"total"`
	}
	_ = json.Unmarshal(hist1.Body.Bytes(), &h1)
	if h1.Total != 1 || int64(h1.Tasks[0]["id"].(float64)) != c1.ID {
		t.Fatalf("expected escaped LIKE match for #%d, got %v", c1.ID, h1)
	}

	hist2 := doReq(t, h, "GET", "/api/history?scope=all&q=Run%20go%20test", "127.0.0.1:47321", "", nil, nil)
	var h2 struct {
		Tasks []row `json:"tasks"`
		Total int   `json:"total"`
	}
	_ = json.Unmarshal(hist2.Body.Bytes(), &h2)
	if h2.Total != 1 || int64(h2.Tasks[0]["id"].(float64)) != c2.ID {
		t.Fatalf("expected micro-step match for #%d, got %v", c2.ID, h2)
	}
}

func TestSSENotificationsAndShutdown(t *testing.T) {
	s := newTestStore(t)
	hub := newEventHub()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := httptest.NewServer(handler(ctx, s, "127.0.0.1", hub))
	// Handler checks Host == 127.0.0.1:<port>, so extract actual port.
	srv.Close()
	srv = httptest.NewUnstartedServer(nil)
	srv.Start()
	defer srv.Close()
	port := strings.Split(srv.Listener.Addr().String(), ":")[1]
	srv.Config.Handler = handler(ctx, s, port, hub)

	resp, err := http.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	defer resp.Body.Close()

	lines := make(chan string, 16)
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()

	// Wait for initial comment ": connected".
	select {
	case line := <-lines:
		if line != ": connected" {
			t.Fatalf("expected ': connected', got %q", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE handshake")
	}

	// Trigger a mutation and expect event: board.
	id, err := addViaHTTP(srv.URL, row{"title": "SSE ping test", "status": "inbox"})
	if err != nil || id == 0 {
		t.Fatalf("addViaHTTP: id=%d err=%v", id, err)
	}
	deadline := time.After(2 * time.Second)
	gotEvent := false
	for !gotEvent {
		select {
		case line := <-lines:
			if line == "event: board" {
				gotEvent = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for SSE board event")
		}
	}

	// Cancelling server context must close SSE stream promptly.
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE stream did not close on context cancellation")
	}
}

func TestCLIAddDirectAndHTTP(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cli.db")
	cfg := config{host: "127.0.0.1", db: dbPath, backupDir: filepath.Join(dir, "backups"), keep: 5}

	id, err := addDirect(cfg, row{
		"title":  "Water plants",
		"status": "quick",
		"color":  "emerald",
		"repeat": "daily",
		"steps":  []any{"Fill watering can"},
	})
	if err != nil || id == 0 {
		t.Fatalf("addDirect: id=%d err=%v", id, err)
	}

	s, err := openStore(cfg)
	if err != nil {
		t.Fatalf("reopenStore: %v", err)
	}
	defer s.Close()
	task := s.task(id)
	if task["title"] != "Water plants" || task["status"] != "quick" || task["repeat"] != "daily" {
		t.Fatalf("unexpected stored task: %v", task)
	}
}

func TestSecurityMiddlewareAndSQLAuthorizer(t *testing.T) {
	s := newTestStore(t)
	h := handler(context.Background(), s, "47321", newEventHub())

	// DNS rebinding Host check
	if rec := doReq(t, h, "GET", "/api/board", "evil.com:47321", "", nil, nil); rec.Code != 403 {
		t.Fatalf("expected 403 for bad Host, got %d", rec.Code)
	}
	// Missing X-Task-Crumb header on write
	if rec := doReq(t, h, "POST", "/api/tasks", "127.0.0.1:47321", "", nil, row{"title": "x"}); rec.Code != 403 {
		t.Fatalf("expected 403 for missing X-Task-Crumb, got %d", rec.Code)
	}
	// Cross-origin Origin header
	if rec := doReq(t, h, "POST", "/api/tasks", "127.0.0.1:47321", "http://evil.com", map[string]string{"X-Task-Crumb": "1"}, row{"title": "x"}); rec.Code != 403 {
		t.Fatalf("expected 403 for cross-origin Origin, got %d", rec.Code)
	}
	// SQL console blocks writes and multi-statement queries
	for _, badSQL := range []string{"DELETE FROM tasks", "SELECT 1; SELECT 2", "ATTACH DATABASE ':memory:' AS x"} {
		rec := doReq(t, h, "POST", "/api/sql", "127.0.0.1:47321", "", map[string]string{"X-Task-Crumb": "1"}, row{"sql": badSQL})
		if rec.Code != 400 {
			t.Fatalf("expected 400 for %q, got %d (%s)", badSQL, rec.Code, rec.Body.String())
		}
	}
}

func TestImportSkipsEmptyTitle(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "src.sqlite")
	c, err := sqlite.Open(fileURI(srcPath))
	if err != nil {
		t.Fatalf("open src: %v", err)
	}
	if err := c.Exec("CREATE TABLE tasks(id INTEGER PRIMARY KEY, title TEXT, status TEXT); INSERT INTO tasks(id,title,status) VALUES(1,NULL,'inbox'),(2,'Real task','next');"); err != nil {
		t.Fatalf("seed src: %v", err)
	}
	_ = c.Close()

	raw, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatalf("read src: %v", err)
	}
	s := newTestStore(t)
	res := s.importDB(raw)
	if res["imported"] != 1 || res["skipped"] != 1 {
		t.Fatalf("expected imported=1 skipped=1, got %v", res)
	}
}

func TestMCPStdioServer(t *testing.T) {
	s := newTestStore(t)
	backend := &mcpBackend{store: s}

	requests := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"capture_task","arguments":{"title":"Refactor auth","steps":["Open auth.go"]}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"break_down_task","arguments":{"task_id":6,"steps":["Read lines 1-30","Sketch interface"],"prepend":true}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"move_task","arguments":{"task_id":6,"status":"focus"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"get_focus","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"daily_review","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"search_history","arguments":{"scope":"all","query":"Sketch"}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"unknown/method"}`,
	}

	var out bytes.Buffer
	if err := serveMCP(strings.NewReader(strings.Join(requests, "\n")+"\n"), &out, backend); err != nil {
		t.Fatalf("serveMCP: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 10 { // 11 requests minus 1 notification
		t.Fatalf("expected 10 responses, got %d:\n%s", len(lines), out.String())
	}

	decodeToolText := func(line string) map[string]any {
		t.Helper()
		var resp struct {
			ID     int64 `json:"id"`
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
			Error *rpcError `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("unmarshal response: %v (%s)", err, line)
		}
		if resp.Error != nil || resp.Result.IsError {
			t.Fatalf("unexpected tool error on id=%d: rpc=%v text=%v", resp.ID, resp.Error, resp.Result.Content)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(resp.Result.Content[0].Text), &payload); err != nil {
			t.Fatalf("unmarshal tool text: %v", err)
		}
		return payload
	}

	// Check tools/list
	var listResp struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	_ = json.Unmarshal([]byte(lines[2]), &listResp)
	if len(listResp.Result.Tools) != 9 {
		t.Fatalf("expected 9 MCP tools, got %d", len(listResp.Result.Tools))
	}

	// Check get_focus confirms prepended step is the doorknob
	focusPayload := decodeToolText(lines[6])
	doorknob := focusPayload["doorknob"].(map[string]any)
	if doorknob["step_text"] != "Read lines 1-30" {
		t.Fatalf("expected prepended first step 'Read lines 1-30', got %v", doorknob)
	}
	stepID := int64(doorknob["id"].(float64))

	// Now complete that step via a follow-up MCP call
	var completeOut bytes.Buffer
	completeReq := `{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"complete_step","arguments":{"step_id":` + itoa(stepID) + `}}}` + "\n"
	if err := serveMCP(strings.NewReader(completeReq), &completeOut, backend); err != nil {
		t.Fatalf("complete_step serveMCP: %v", err)
	}
	comp := decodeToolText(strings.TrimSpace(completeOut.String()))
	if intDefault(comp["remaining"], -1) != 2 {
		t.Fatalf("expected 2 remaining steps, got %v", comp)
	}

	// Check search_history matched prepended step
	histPayload := decodeToolText(lines[8])
	if intDefault(histPayload["total"], 0) != 1 {
		t.Fatalf("expected 1 history match for 'Sketch', got %v", histPayload)
	}

	// Check unknown method returned -32601
	var errResp rpcResponse
	_ = json.Unmarshal([]byte(lines[9]), &errResp)
	if errResp.Error == nil || errResp.Error.Code != -32601 {
		t.Fatalf("expected -32601 on unknown method, got %+v", errResp.Error)
	}
}

func TestMCPProxiesToLiveServerAndTriggersSSE(t *testing.T) {
	s := newTestStore(t)
	hub := newEventHub()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := httptest.NewUnstartedServer(nil)
	srv.Start()
	defer srv.Close()
	port := strings.Split(srv.Listener.Addr().String(), ":")[1]
	srv.Config.Handler = handler(ctx, s, port, hub)

	resp, err := http.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	defer resp.Body.Close()

	lines := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	<-lines // ": connected"

	var out bytes.Buffer
	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"capture_task","arguments":{"title":"From MCP","quick":true}}}` + "\n"
	if err := serveMCP(strings.NewReader(req), &out, &mcpBackend{baseURL: srv.URL}); err != nil {
		t.Fatalf("serveMCP over HTTP: %v", err)
	}

	deadline := time.After(2 * time.Second)
	for {
		select {
		case line := <-lines:
			if line == "event: board" {
				return
			}
		case <-deadline:
			t.Fatal("expected SSE board event from MCP HTTP proxy")
		}
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }
