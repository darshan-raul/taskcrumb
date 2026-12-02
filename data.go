package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	sqlite "github.com/ncruces/go-sqlite3"
)

type backupFile struct {
	path     string
	modified time.Time
}

func (s *store) backups() []backupFile {
	result := []backupFile{}
	if s.cfg.memory() {
		return result
	}
	files, err := os.ReadDir(s.cfg.backupDir)
	if err != nil {
		return result
	}
	for _, entry := range files {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasPrefix(name, "taskcrumb-") || !strings.HasSuffix(name, ".db") {
			continue
		}
		info, err := entry.Info()
		if err == nil {
			result = append(result, backupFile{filepath.Join(s.cfg.backupDir, name), info.ModTime()})
		}
	}
	slices.SortFunc(result, func(a, b backupFile) int {
		if order := a.modified.Compare(b.modified); order != 0 {
			return order
		}
		return strings.Compare(a.path, b.path)
	})
	return result
}

func (s *store) status() row {
	result := row{"version": version, "db_path": s.cfg.db, "db_bytes": 0, "backup_dir": nil,
		"backup_count": 0, "backup_keep": s.cfg.keep, "last_backup": nil}
	if !s.cfg.memory() {
		if info, err := os.Stat(s.cfg.db); err == nil {
			result["db_bytes"] = info.Size()
		}
		files := s.backups()
		result["backup_dir"] = s.cfg.backupDir
		result["backup_count"] = len(files)
		if len(files) > 0 {
			result["last_backup"] = files[len(files)-1].modified.UTC().Format(time.RFC3339)
		}
	}
	return result
}

func (s *store) snapshot(dir string) string {
	// VACUUM INTO accepts an existing empty file, so create it privately first.
	file, err := os.CreateTemp(dir, ".taskcrumb-snapshot-*")
	check(err)
	name := file.Name()
	good := false
	defer func() {
		if !good {
			_ = os.Remove(name)
		}
	}()
	check(file.Close())
	s.exec("VACUUM INTO ?", fileURI(name))
	verifySnapshot(name)
	good = true
	return name
}

func verifySnapshot(path string) {
	conn, err := sqlite.OpenFlags(fileURI(path), sqlite.OPEN_READONLY|sqlite.OPEN_URI)
	check(err)
	defer conn.Close()
	rows := query(conn, "PRAGMA quick_check")
	if len(rows) != 1 || rows[0]["quick_check"] != "ok" {
		check(fmt.Errorf("invalid SQLite snapshot %s", path))
	}
}

func (s *store) backup(reason string) string {
	check(os.MkdirAll(s.cfg.backupDir, 0700))
	tmp := s.snapshot(s.cfg.backupDir)
	defer os.Remove(tmp)
	name := fmt.Sprintf("taskcrumb-%s-%s-%s.db", time.Now().Format("20060102-150405"), reason,
		strings.TrimPrefix(filepath.Base(tmp), ".taskcrumb-snapshot-"))
	path := filepath.Join(s.cfg.backupDir, name)
	check(os.Rename(tmp, path))
	files := s.backups()
	for _, file := range files[:max(0, len(files)-s.cfg.keep)] {
		if err := os.Remove(file.path); err != nil {
			log.Printf("prune backup: %v", err)
		}
	}
	return path
}
func (s *store) checkBackup() (err error) {
	s.Lock()
	defer s.Unlock()
	defer capture(&err)
	files := s.backups()
	if len(files) == 0 || time.Since(files[len(files)-1].modified) > 24*time.Hour {
		s.backup("auto")
	}
	return nil
}
func (s *store) backupLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		if err := s.checkBackup(); err != nil {
			log.Printf("automatic backup: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *store) importDB(raw []byte) (result row) {
	if !bytes.HasPrefix(raw, []byte("SQLite format 3\x00")) {
		reject(400, "that file is not a SQLite database")
	}
	dir, err := os.MkdirTemp("", "taskcrumb-import-")
	check(err)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "import.db")
	check(os.WriteFile(path, raw, 0600))
	// Translate source database errors without masking destination failures.
	tasks, steps, err := readImport(path)
	if err != nil {
		reject(400, err.Error())
	}
	if !s.cfg.memory() {
		s.backup("pre-import")
	}
	imported, skipped := 0, 0
	now := timestamp()
	s.tx(func() {
		for _, task := range tasks {
			if truth(task["deleted_at"]) {
				skipped++
				continue
			}
			title := strings.TrimSpace(importText(task["title"]))
			if title == "" {
				skipped++
				continue
			}
			status := textValue(task["status"])
			if !slices.Contains(statuses, status) {
				status = "inbox"
			}
			if status == "focus" {
				status = "next"
			}
			color := textValue(task["color"])
			if !slices.Contains(colors, color) {
				color = "amber"
			}
			created := textValue(task["created_at"])
			if created == "" {
				created = now
			}
			var completed any
			if status == "done" {
				completed = task["completed_at"]
				if !truth(completed) {
					completed = now
				}
			}
			var repeat, repeatTarget, availableOn any
			if r := textValue(task["repeat"]); slices.Contains(repeats, r) {
				repeat = r
				if rt := textValue(task["repeat_target"]); slices.Contains(repeatTargets, rt) {
					repeatTarget = rt
				}
			}
			if avail := textValue(task["available_on"]); avail != "" {
				availableOn = avail
			}
			id := s.exec(`INSERT INTO tasks(title,status,color,position,created_at,updated_at,status_changed_at,completed_at,archived_at,repeat,repeat_target,available_on)
      VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, limitText(title, 500), status, color, len(s.column(status, -1)), created, now, now, completed, task["archived_at"], repeat, repeatTarget, availableOn)
			group := steps[task["id"]]
			for i, step := range group {
				s.addStep(id, step.text, i, step.done, now)
			}
			s.event(id, "imported", nil, status, nil, now)
			imported++
		}
	})
	return row{"imported": imported, "skipped": skipped}
}

type importedStep struct {
	text string
	done bool
}

func importText(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
func readImport(path string) (tasks []row, steps map[any][]importedStep, err error) {
	defer capture(&err)
	c, err := sqlite.OpenFlags(fileURI(path), sqlite.OPEN_READONLY|sqlite.OPEN_URI)
	check(err)
	defer c.Close()
	check(c.Exec("PRAGMA trusted_schema=OFF"))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c.SetInterrupt(ctx)
	result := query(c, "PRAGMA quick_check")
	if len(result) != 1 || result[0]["quick_check"] != "ok" {
		return nil, nil, fmt.Errorf("database file is corrupt")
	}
	columns := func(table string) map[string]bool {
		cols := map[string]bool{}
		for _, r := range query(c, "PRAGMA table_info("+table+")") {
			cols[textValue(r["name"])] = true
		}
		return cols
	}
	cols := columns("tasks")
	if !cols["title"] || !cols["status"] {
		return nil, nil, fmt.Errorf("no Task Crumb 'tasks' table found in that file")
	}
	order := []string{"status"}
	for _, key := range []string{"position", "id"} {
		if cols[key] {
			order = append(order, key)
		}
	}
	tasks = query(c, "SELECT * FROM tasks ORDER BY "+strings.Join(order, ","))
	stepCols := columns("micro_steps")
	steps = map[any][]importedStep{}
	if cols["id"] && stepCols["task_id"] && stepCols["step_text"] {
		order := []string{"task_id"}
		for _, key := range []string{"sort_order", "id"} {
			if stepCols[key] {
				order = append(order, key)
			}
		}
		for _, step := range query(c, "SELECT * FROM micro_steps ORDER BY "+strings.Join(order, ",")) {
			key := step["task_id"]
			steps[key] = append(steps[key], importedStep{limitText(importText(step["step_text"]), 500), truth(step["is_done"])})
		}
	}
	return tasks, steps, nil
}

func (s *store) console(ctx context.Context, sql string) (result row, err error) {
	defer capture(&err)
	c := s.Conn
	if !s.cfg.memory() {
		c, err = sqlite.OpenFlags(fileURI(s.cfg.db), sqlite.OPEN_READONLY|sqlite.OPEN_URI)
		check(err)
		defer c.Close()
		check(c.Exec("PRAGMA trusted_schema=OFF"))
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	old := c.SetInterrupt(ctx)
	defer c.SetInterrupt(old)

	check(c.SetAuthorizer(func(action sqlite.AuthorizerActionCode, name, arg, schema, inner string) sqlite.AuthorizerReturnCode {
		switch action {
		case sqlite.AUTH_SELECT, sqlite.AUTH_READ, sqlite.AUTH_RECURSIVE:
			return sqlite.AUTH_OK
		case sqlite.AUTH_FUNCTION:
			if strings.EqualFold(arg, "load_extension") {
				return sqlite.AUTH_DENY
			}
			return sqlite.AUTH_OK
		case sqlite.AUTH_PRAGMA:
			switch strings.ToLower(name) {
			case "table_info", "table_xinfo", "index_list", "index_info", "index_xinfo", "foreign_key_list":
				return sqlite.AUTH_OK
			case "user_version", "schema_version", "foreign_keys", "journal_mode", "integrity_check", "quick_check", "foreign_key_check":
				if arg == "" {
					return sqlite.AUTH_OK
				}
			}
		}
		return sqlite.AUTH_DENY
	}))
	defer c.SetAuthorizer(nil)
	stmt, tail, err := c.Prepare(sql)
	check(err)
	if stmt == nil {
		return row{"columns": []string{}, "rows": [][]any{}, "truncated": false}, nil
	}
	defer stmt.Close()
	remaining, _, err := c.Prepare(tail)
	check(err)
	if remaining != nil {
		remaining.Close()
		return nil, fmt.Errorf("only one SQL statement is allowed")
	}
	if !stmt.ReadOnly() {
		return nil, fmt.Errorf("statement must be read-only")
	}
	columns := make([]string, stmt.ColumnCount())
	for i := range columns {
		columns[i] = stmt.ColumnName(i)
	}
	rows := [][]any{}
	truncated := false
	for stmt.Step() {
		if len(rows) == 500 {
			truncated = true
			break
		}
		values := make([]any, len(columns))
		for i := range values {
			values[i] = cell(stmt, i)
		}
		rows = append(rows, values)
	}
	check(stmt.Err())
	return row{"columns": columns, "rows": rows, "truncated": truncated}, nil
}
