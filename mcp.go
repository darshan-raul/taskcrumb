package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

const mcpProtocolVersion = "2024-11-05"

const mcpInstructions = `Task Crumb is a local ADHD-first kanban board.
Core rules:
- Single In Flight task: moving a task to "focus" bumps any previous focus task back to the top of "next".
- Every daunting task starts with a 2-minute physical "doorknob" (its first unchecked micro-step). Use break_down_task (with prepend=true to shrink the first step) to turn vague tasks into tiny physical actions.
- New captures default to "inbox" (Brain Dump) or "quick" (Quick Wins <=10 min total). Avoid flooding "next" past the user's WIP cap.`

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type mcpBackend struct {
	cfg     config
	baseURL string
	store   *store
}

type memResponseWriter struct {
	header http.Header
	buf    bytes.Buffer
	code   int
}

func (w *memResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}
func (w *memResponseWriter) WriteHeader(code int)        { w.code = code }
func (w *memResponseWriter) Write(p []byte) (int, error) { return w.buf.Write(p) }

func runMCP(in io.Reader, out io.Writer) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	backend := &mcpBackend{cfg: cfg}
	if cfg.memory() {
		s, err := openStore(cfg)
		if err != nil {
			return err
		}
		defer s.Close()
		backend.store = s
	}
	return serveMCP(in, out, backend)
}

func serveMCP(in io.Reader, out io.Writer, backend *mcpBackend) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), 4<<20)
	enc := json.NewEncoder(out)

	write := func(resp rpcResponse) error {
		return enc.Encode(resp)
	}

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			if err := write(rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32700, Message: "parse error"},
			}); err != nil {
				return err
			}
			continue
		}

		// Notifications have no id (or null id) and must not receive a response.
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}

		res, rpcErr := backend.dispatch(req.Method, req.Params)
		resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
		if rpcErr != nil {
			resp.Error = rpcErr
		} else {
			resp.Result = res
		}
		if err := write(resp); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func (b *mcpBackend) dispatch(method string, rawParams json.RawMessage) (any, *rpcError) {
	switch method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(rawParams, &p)
		proto := p.ProtocolVersion
		if proto == "" {
			proto = mcpProtocolVersion
		}
		return row{
			"protocolVersion": proto,
			"capabilities":    row{"tools": row{}},
			"serverInfo":      row{"name": "taskcrumb", "version": version},
			"instructions":    mcpInstructions,
		}, nil

	case "ping":
		return row{}, nil

	case "tools/list":
		return row{"tools": mcpTools()}, nil

	case "tools/call":
		var p struct {
			Name      string `json:"name"`
			Arguments row    `json:"arguments"`
		}
		if err := json.Unmarshal(rawParams, &p); err != nil || p.Name == "" {
			return nil, &rpcError{Code: -32602, Message: "invalid tools/call params"}
		}
		if p.Arguments == nil {
			p.Arguments = row{}
		}
		result, err := b.callTool(p.Name, p.Arguments)
		if err != nil {
			return row{
				"content": []row{{"type": "text", "text": err.Error()}},
				"isError": true,
			}, nil
		}
		pretty, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			return nil, &rpcError{Code: -32603, Message: err.Error()}
		}
		return row{
			"content": []row{{"type": "text", "text": string(pretty)}},
			"isError": false,
		}, nil

	default:
		return nil, &rpcError{Code: -32601, Message: "method not found: " + method}
	}
}

func (b *mcpBackend) call(method, reqPath string, body any) (int, []byte, error) {
	var bodyBytes []byte
	if body != nil {
		var err error
		bodyBytes, err = json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
	}

	dispatchLocal := func(s *store) (int, []byte, error) {
		var r io.Reader
		if bodyBytes != nil {
			r = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequest(method, "http://127.0.0.1:47321"+reqPath, r)
		if err != nil {
			return 0, nil, err
		}
		req.Host = "127.0.0.1:47321"
		if method != "GET" {
			req.Header.Set("X-Task-Crumb", "1")
			req.Header.Set("Content-Type", "application/json")
		}
		w := &memResponseWriter{code: 200}
		handler(context.Background(), s, "47321", nil).ServeHTTP(w, req)
		return w.code, w.buf.Bytes(), nil
	}

	if b.store != nil {
		return dispatchLocal(b.store)
	}

	targetURL := b.baseURL
	if targetURL == "" && !b.cfg.memory() && b.cfg.port != 0 {
		addr := "http://" + net.JoinHostPort(b.cfg.host, strconv.Itoa(b.cfg.port))
		if sameBoard(addr, b.cfg) {
			targetURL = addr
		}
	}
	if targetURL != "" {
		var r io.Reader
		if bodyBytes != nil {
			r = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequest(method, targetURL+reqPath, r)
		if err != nil {
			return 0, nil, err
		}
		if method != "GET" {
			req.Header.Set("X-Task-Crumb", "1")
			req.Header.Set("Content-Type", "application/json")
		}
		client := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		return resp.StatusCode, raw, err
	}

	cfg := b.cfg
	if err := os.MkdirAll(filepath.Dir(cfg.db), 0700); err != nil {
		return 0, nil, err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(cfg.db))
	if err != nil {
		return 0, nil, err
	}
	cfg.db = filepath.Join(parent, filepath.Base(cfg.db))
	if resolved, err := filepath.EvalSymlinks(cfg.db); err == nil {
		cfg.db = resolved
	}
	lock := flock.New(cfg.db+".lock", flock.SetPermissions(0600))
	locked, err := lock.TryLock()
	if err != nil {
		return 0, nil, err
	}
	if !locked {
		return 0, nil, fmt.Errorf("database %s is already open in another Task Crumb process", cfg.db)
	}
	defer lock.Close()

	s, err := openStore(cfg)
	if err != nil {
		return 0, nil, err
	}
	defer s.Close()

	code, raw, err := dispatchLocal(s)
	_ = s.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	return code, raw, err
}

func (b *mcpBackend) callJSON(method, reqPath string, body any) (map[string]any, error) {
	code, raw, err := b.call(method, reqPath, body)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("status %d: %s", code, strings.TrimSpace(string(raw)))
	}
	if code >= 400 {
		if msg, _ := out["error"].(string); msg != "" {
			return nil, errors.New(msg)
		}
		return nil, fmt.Errorf("request failed with status %d", code)
	}
	return out, nil
}

func mcpInt(args row, key string) (int64, bool, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return 0, false, nil
	}
	f, ok := v.(float64)
	if !ok || float64(int64(f)) != f {
		return 0, false, fmt.Errorf("'%s' must be an integer", key)
	}
	return int64(f), true, nil
}

func mcpRequiredInt(args row, key string) (int64, error) {
	n, ok, err := mcpInt(args, key)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("'%s' is required", key)
	}
	return n, nil
}

func mcpStringSlice(args row, key string) ([]string, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return nil, nil
	}
	raw, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("'%s' must be an array of strings", key)
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("'%s' must contain strings", key)
		}
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out, nil
}

func (b *mcpBackend) callTool(name string, args row) (any, error) {
	switch name {
	case "get_board":
		board, err := b.callJSON("GET", "/api/board", nil)
		if err != nil {
			return nil, err
		}
		if filter := textValue(args["status"]); filter != "" {
			rawTasks, _ := board["tasks"].([]any)
			filtered := []any{}
			for _, item := range rawTasks {
				if m, ok := item.(map[string]any); ok && textValue(m["status"]) == filter {
					filtered = append(filtered, m)
				}
			}
			board["tasks"] = filtered
		}
		return board, nil

	case "get_focus":
		board, err := b.callJSON("GET", "/api/board", nil)
		if err != nil {
			return nil, err
		}
		rawTasks, _ := board["tasks"].([]any)
		var focusTask map[string]any
		var oldestQuick map[string]any
		for _, item := range rawTasks {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch textValue(m["status"]) {
			case "focus":
				if focusTask == nil {
					focusTask = m
				}
			case "quick":
				if oldestQuick == nil || textValue(m["status_changed_at"]) < textValue(oldestQuick["status_changed_at"]) {
					oldestQuick = m
				}
			}
		}
		var doorknob any
		if focusTask != nil {
			if steps, ok := focusTask["steps"].([]any); ok {
				for _, step := range steps {
					if sm, ok := step.(map[string]any); ok && intDefault(sm["is_done"], 0) == 0 {
						doorknob = sm
						break
					}
				}
			}
		}
		return row{
			"focus":        focusTask,
			"doorknob":     doorknob,
			"oldest_quick": oldestQuick,
			"stats":        board["stats"],
		}, nil

	case "capture_task":
		title := strings.TrimSpace(textValue(args["title"]))
		if title == "" {
			return nil, fmt.Errorf("'title' is required")
		}
		status := "inbox"
		if truth(args["quick"]) {
			status = "quick"
		}
		payload := row{"title": title, "status": status}
		if c := textValue(args["color"]); c != "" {
			payload["color"] = c
		}
		if r := textValue(args["repeat"]); r != "" {
			payload["repeat"] = r
		}
		if steps, err := mcpStringSlice(args, "steps"); err != nil {
			return nil, err
		} else if len(steps) > 0 {
			arr := make([]any, len(steps))
			for i, s := range steps {
				arr[i] = s
			}
			payload["steps"] = arr
		}
		return b.callJSON("POST", "/api/tasks", payload)

	case "break_down_task":
		taskID, err := mcpRequiredInt(args, "task_id")
		if err != nil {
			return nil, err
		}
		steps, err := mcpStringSlice(args, "steps")
		if err != nil {
			return nil, err
		}
		if len(steps) == 0 {
			return nil, fmt.Errorf("'steps' must contain at least one non-empty step")
		}
		var beforeStepID any
		if truth(args["prepend"]) {
			board, err := b.callJSON("GET", "/api/board", nil)
			if err != nil {
				return nil, err
			}
			for _, listKey := range []string{"tasks", "upcoming"} {
				items, _ := board[listKey].([]any)
				for _, item := range items {
					m, ok := item.(map[string]any)
					if !ok || int64(intDefault(m["id"], 0)) != taskID {
						continue
					}
					rawSteps, _ := m["steps"].([]any)
					for _, st := range rawSteps {
						if sm, ok := st.(map[string]any); ok && intDefault(sm["is_done"], 0) == 0 {
							beforeStepID = sm["id"]
							break
						}
					}
				}
			}
		}
		created := make([]any, 0, len(steps))
		for _, text := range steps {
			body := row{"text": text}
			if beforeStepID != nil {
				body["before_step_id"] = beforeStepID
			}
			res, err := b.callJSON("POST", fmt.Sprintf("/api/tasks/%d/steps", taskID), body)
			if err != nil {
				return nil, err
			}
			created = append(created, res["id"])
		}
		return row{"task_id": taskID, "added_step_ids": created}, nil

	case "complete_step":
		stepID, err := mcpRequiredInt(args, "step_id")
		if err != nil {
			return nil, err
		}
		done := true
		if v, exists := args["done"]; exists {
			done = truth(v)
		}
		return b.callJSON("PATCH", fmt.Sprintf("/api/steps/%d", stepID), row{"is_done": done})

	case "move_task":
		taskID, err := mcpRequiredInt(args, "task_id")
		if err != nil {
			return nil, err
		}
		status := textValue(args["status"])
		if status == "" {
			return nil, fmt.Errorf("'status' is required")
		}
		body := row{"status": status}
		if idx, ok, err := mcpInt(args, "index"); err != nil {
			return nil, err
		} else if ok {
			body["index"] = idx
		}
		return b.callJSON("POST", fmt.Sprintf("/api/tasks/%d/move", taskID), body)

	case "edit_task":
		taskID, err := mcpRequiredInt(args, "task_id")
		if err != nil {
			return nil, err
		}
		body := row{}
		for _, k := range []string{"title", "color", "repeat", "repeat_target"} {
			if v, ok := args[k]; ok {
				if v == nil {
					body[k] = ""
				} else {
					body[k] = textValue(v)
				}
			}
		}
		return b.callJSON("PATCH", fmt.Sprintf("/api/tasks/%d", taskID), body)

	case "daily_review":
		return b.callJSON("GET", "/api/review", nil)

	case "search_history":
		q := url.Values{}
		if s := textValue(args["query"]); s != "" {
			q.Set("q", s)
		}
		if s := textValue(args["scope"]); s != "" {
			q.Set("scope", s)
		}
		if n, ok, err := mcpInt(args, "limit"); err != nil {
			return nil, err
		} else if ok {
			q.Set("limit", strconv.FormatInt(n, 10))
		}
		return b.callJSON("GET", "/api/history?"+q.Encode(), nil)

	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}

func mcpTools() []row {
	return []row{
		{
			"name":        "get_board",
			"description": "Get tasks, micro-steps, upcoming routines, stats, and settings from the Task Crumb board.",
			"inputSchema": row{
				"type": "object",
				"properties": row{
					"status": row{
						"type":        "string",
						"enum":        statuses,
						"description": "Optional column filter (inbox, quick, next, focus, done, someday).",
					},
				},
			},
		},
		{
			"name":        "get_focus",
			"description": "Get the single In Flight task, its current 2-minute doorknob micro-step, the oldest Quick Win, and today's stats.",
			"inputSchema": row{"type": "object", "properties": row{}},
		},
		{
			"name":        "capture_task",
			"description": "Capture a new task into Brain Dump (inbox) or Quick Wins (quick <=10m total).",
			"inputSchema": row{
				"type":     "object",
				"required": []string{"title"},
				"properties": row{
					"title":  row{"type": "string", "description": "Task title (max 500 chars)."},
					"quick":  row{"type": "boolean", "description": "True if the whole task takes <=10 minutes (puts it in Quick Wins)."},
					"steps":  row{"type": "array", "items": row{"type": "string"}, "description": "Optional 2-minute physical micro-steps."},
					"color":  row{"type": "string", "enum": colors},
					"repeat": row{"type": "string", "enum": repeats, "description": "Optional repeat schedule on completion."},
				},
			},
		},
		{
			"name":        "break_down_task",
			"description": "Add concrete 2-minute physical micro-steps to a task. Set prepend=true to shrink/insert before the current first open step.",
			"inputSchema": row{
				"type":     "object",
				"required": []string{"task_id", "steps"},
				"properties": row{
					"task_id": row{"type": "integer", "description": "Target task ID."},
					"steps":   row{"type": "array", "items": row{"type": "string"}, "description": "Micro-steps in execution order."},
					"prepend": row{"type": "boolean", "description": "Insert before the task's current first open step (acts like Shrink)."},
				},
			},
		},
		{
			"name":        "complete_step",
			"description": "Mark a micro-step done (or undone) and get the remaining open step count.",
			"inputSchema": row{
				"type":     "object",
				"required": []string{"step_id"},
				"properties": row{
					"step_id": row{"type": "integer"},
					"done":    row{"type": "boolean", "description": "Defaults to true."},
				},
			},
		},
		{
			"name":        "move_task",
			"description": "Move a task to another column. Moving to 'focus' bumps any current In Flight task back to the top of 'next'; moving a repeating task to 'done' schedules its next instance.",
			"inputSchema": row{
				"type":     "object",
				"required": []string{"task_id", "status"},
				"properties": row{
					"task_id": row{"type": "integer"},
					"status":  row{"type": "string", "enum": statuses},
					"index":   row{"type": "integer", "description": "Optional 0-based position in target column."},
				},
			},
		},
		{
			"name":        "edit_task",
			"description": "Edit a task's title, color, or repeat settings (pass empty string to clear repeat).",
			"inputSchema": row{
				"type":     "object",
				"required": []string{"task_id"},
				"properties": row{
					"task_id":       row{"type": "integer"},
					"title":         row{"type": "string"},
					"color":         row{"type": "string", "enum": colors},
					"repeat":        row{"type": "string", "description": "daily, weekdays, weekly, or empty string to clear."},
					"repeat_target": row{"type": "string", "enum": repeatTargets},
				},
			},
		},
		{
			"name":        "daily_review",
			"description": "Get today's wind-down review: stats, tasks completed today, unarchived count, current focus, and candidate next tasks.",
			"inputSchema": row{"type": "object", "properties": row{}},
		},
		{
			"name":        "search_history",
			"description": "Search archived, done, or all tasks by title or micro-step text.",
			"inputSchema": row{
				"type": "object",
				"properties": row{
					"query": row{"type": "string"},
					"scope": row{"type": "string", "enum": []string{"archived", "done", "all"}},
					"limit": row{"type": "integer"},
				},
			},
		},
	}
}
