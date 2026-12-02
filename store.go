package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	sqlite "github.com/ncruces/go-sqlite3"
	_ "github.com/ncruces/go-sqlite3/embed"
)

//go:embed schema/*.sql
var migrations embed.FS

const schemaVersion = 3
const live = "deleted_at IS NULL AND archived_at IS NULL AND (available_on IS NULL OR available_on <= date('now','localtime'))"

type row map[string]any
type store struct {
	*sqlite.Conn
	sync.Mutex
	cfg config
}

// Each store operation runs behind a transaction or request boundary. Convert
// database failures there after deferred statements and rollbacks have run.
type operationFailure struct{ err error }

func check(err error) {
	if err != nil {
		panic(operationFailure{err})
	}
}
func capture(err *error) {
	if v := recover(); v != nil {
		if failure, ok := v.(operationFailure); ok {
			*err = failure.err
			return
		}
		panic(v)
	}
}

func timestamp() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

func fileURI(path string) string {
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}

func openStore(cfg config) (result *store, err error) {
	defer capture(&err)
	path := cfg.db
	if !cfg.memory() {
		check(os.MkdirAll(filepath.Dir(path), 0700))
		file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		check(err)
		check(file.Close())
		path = fileURI(path)
	}
	conn, err := sqlite.Open(path)
	check(err)
	keep := false
	defer func() {
		if !keep {
			conn.Close()
		}
	}()
	s := &store{Conn: conn, cfg: cfg}
	check(conn.BusyTimeout(5 * time.Second))
	check(conn.Exec("PRAGMA foreign_keys=ON; PRAGMA trusted_schema=OFF"))
	version := s.one("PRAGMA user_version").(int64)
	if version > schemaVersion {
		check(fmt.Errorf("database schema v%d is newer than supported v%d", version, schemaVersion))
	}
	if !cfg.memory() {
		check(conn.Exec("PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL"))
	}
	if version > 0 && version < schemaVersion && !cfg.memory() {
		s.backup("pre-migrate")
	}
	if version < schemaVersion {
		s.migrate(version)
	}
	s.exec("DELETE FROM tasks WHERE deleted_at IS NOT NULL AND julianday('now') - julianday(deleted_at) > 30")
	keep = true
	return s, nil
}

func (s *store) migrate(version int64) {
	check(s.Exec("PRAGMA foreign_keys=OFF"))
	defer func() { check(s.Exec("PRAGMA foreign_keys=ON")) }()
	s.tx(func() {
		for next := version + 1; next <= schemaVersion; next++ {
			script, err := fs.ReadFile(migrations, fmt.Sprintf("schema/%d.sql", next))
			check(err)
			check(s.Exec(string(script)))
			if len(s.query("PRAGMA foreign_key_check")) > 0 {
				check(fmt.Errorf("migration v%d broke foreign keys", next))
			}
			check(s.Exec(fmt.Sprintf("PRAGMA user_version=%d", next)))
		}
		if version == 0 {
			s.seed()
		}
	})
}

func (s *store) tx(fn func()) {
	check(s.Exec("BEGIN IMMEDIATE"))
	defer func() {
		if !s.GetAutocommit() {
			_ = s.Exec("ROLLBACK")
		}
	}()
	fn()
	check(s.Exec("COMMIT"))
}

func prepare(c *sqlite.Conn, sql string, args ...any) *sqlite.Stmt {
	stmt, _, err := c.Prepare(sql)
	check(err)
	bound := false
	defer func() {
		if !bound {
			stmt.Close()
		}
	}()
	for i, arg := range args {
		switch v := arg.(type) {
		case nil:
			check(stmt.BindNull(i + 1))
		case string:
			check(stmt.BindText(i+1, v))
		case int:
			check(stmt.BindInt(i+1, v))
		case int64:
			check(stmt.BindInt64(i+1, v))
		default:
			panic(fmt.Sprintf("unsupported SQLite argument %T", arg))
		}
	}
	bound = true
	return stmt
}

func cell(stmt *sqlite.Stmt, i int) any {
	switch stmt.ColumnType(i) {
	case sqlite.INTEGER:
		return stmt.ColumnInt64(i)
	case sqlite.FLOAT:
		return stmt.ColumnFloat(i)
	case sqlite.TEXT:
		return stmt.ColumnText(i)
	case sqlite.BLOB:
		return fmt.Sprintf("<blob %d bytes>", len(stmt.ColumnRawBlob(i)))
	default:
		return nil
	}
}

func query(c *sqlite.Conn, sql string, args ...any) []row {
	stmt := prepare(c, sql, args...)
	defer stmt.Close()
	result := []row{}
	for stmt.Step() {
		entry := row{}
		for i := 0; i < stmt.ColumnCount(); i++ {
			entry[stmt.ColumnName(i)] = cell(stmt, i)
		}
		result = append(result, entry)
	}
	check(stmt.Err())
	return result
}
func (s *store) query(sql string, args ...any) []row { return query(s.Conn, sql, args...) }
func (s *store) exec(sql string, args ...any) int64 {
	stmt := prepare(s.Conn, sql, args...)
	defer stmt.Close()
	for stmt.Step() {
	}
	check(stmt.Err())
	return s.LastInsertRowID()
}
func (s *store) one(sql string, args ...any) any {
	stmt := prepare(s.Conn, sql, args...)
	defer stmt.Close()
	if stmt.Step() {
		return cell(stmt, 0)
	}
	check(stmt.Err())
	return nil
}

var defaults = row{
	"someday_days": 7, "next_cap": 3, "timer_minutes": 5, "quick_minutes": 5,
	"quick_nag_days": 2, "chime_minutes": 15, "tick": true, "volume": 0.5,
	"theme": "coral", "noise": false, "reduce_motion": false,
}

func (s *store) settings() row {
	result := row{}
	for k, v := range defaults {
		result[k] = v
	}
	for _, r := range s.query("SELECT key,value FROM settings") {
		key := r["key"].(string)
		var value any
		if _, exists := defaults[key]; exists && json.Unmarshal([]byte(r["value"].(string)), &value) == nil {
			result[key] = value
		}
	}
	return result
}

func (s *store) event(id int64, event string, from, to, detail any, at string) {
	s.exec("INSERT INTO task_events(task_id,event,from_status,to_status,detail,at) VALUES(?,?,?,?,?,?)", id, event, from, to, detail, at)
}
func (s *store) task(id int64) row {
	rows := s.query("SELECT * FROM tasks WHERE id=? AND "+live, id)
	if len(rows) == 0 {
		reject(404, fmt.Sprintf("task #%d not found", id))
	}
	return rows[0]
}
func (s *store) activeTask(id int64) row {
	rows := s.query("SELECT * FROM tasks WHERE id=? AND deleted_at IS NULL AND archived_at IS NULL", id)
	if len(rows) == 0 {
		reject(404, fmt.Sprintf("task #%d not found", id))
	}
	return rows[0]
}
func (s *store) step(id int64) row {
	rows := s.query("SELECT s.* FROM micro_steps s JOIN tasks t ON t.id=s.task_id WHERE s.id=? AND t.deleted_at IS NULL", id)
	if len(rows) == 0 {
		reject(404, fmt.Sprintf("step #%d not found", id))
	}
	return rows[0]
}
func ids(rows []row) []int64 {
	result := make([]int64, 0, len(rows))
	for _, r := range rows {
		result = append(result, r["id"].(int64))
	}
	return result
}
func (s *store) column(status string, exclude int64) []int64 {
	return ids(s.query("SELECT id FROM tasks WHERE status=? AND "+live+" AND id!=? ORDER BY position,id", status, exclude))
}
func (s *store) steps(task int64) []int64 {
	return ids(s.query("SELECT id FROM micro_steps WHERE task_id=? ORDER BY sort_order,id", task))
}
func (s *store) rank(order []int64, step bool) {
	sql := "UPDATE tasks SET position=? WHERE id=?"
	if step {
		sql = "UPDATE micro_steps SET sort_order=? WHERE id=?"
	}
	for i, id := range order {
		s.exec(sql, i, id)
	}
}
func (s *store) place(id int64, status string, index *int, now string) {
	from := s.task(id)["status"].(string)
	order := s.column(status, id)
	pos := len(order)
	if status == "done" {
		pos = 0
	}
	if index != nil {
		pos = max(0, min(*index, len(order)))
	}
	s.rank(slices.Insert(order, pos, id), false)
	if from != status {
		s.exec(`UPDATE tasks SET status=?,status_changed_at=?,updated_at=?,completed_at=?,
    started_at=CASE WHEN ?='focus' THEN COALESCE(started_at,?) ELSE started_at END WHERE id=?`,
			status, now, now, when(status == "done", now), status, now, id)
		s.event(id, "moved", from, status, nil, now)
		s.rank(s.column(from, -1), false)
	}
}
func (s *store) bumpFocus(id int64, now string) []int64 {
	bumped := s.column("focus", id)
	top := 0
	for _, other := range bumped {
		s.place(other, "next", &top, now)
	}
	return bumped
}
func (s *store) touch(id int64, now string) {
	s.exec("UPDATE tasks SET updated_at=? WHERE id=?", now, id)
}

func when(ok bool, v any) any {
	if ok {
		return v
	}
	return nil
}
func bit(ok bool) int {
	if ok {
		return 1
	}
	return 0
}

func (s *store) addStep(id int64, text string, pos int, done bool, now string) int64 {
	return s.exec("INSERT INTO micro_steps(task_id,step_text,sort_order,is_done,created_at,done_at) VALUES(?,?,?,?,?,?)", id, text, pos, bit(done), now, when(done, now))
}
func (s *store) seed() {
	now := timestamp()
	samples := []struct {
		title, status, color string
		steps                []string
	}{
		{"Try the flip timer on a micro-step", "focus", "amber", []string{"Press the ▶ next to this step", "Listen to the tick, then press ✓ Step done", "Press M for the mindful clock"}},
		{"Learn the keys", "next", "cyan", []string{"Press ? to see the shortcuts", "Close it with Esc"}},
		{"Brain-dump everything that's nagging you", "inbox", "violet", []string{"Type the first nagging thing into TASK > and hit Enter"}},
		{"Opened Task Crumb", "done", "emerald", []string{"Double-click the icon"}},
		{"Quick win: press ▶ 5m on me, then ✓", "quick", "emerald", nil},
	}
	for _, sample := range samples {
		id := s.exec(`INSERT INTO tasks(title,status,color,position,created_at,updated_at,status_changed_at,started_at,completed_at)
    VALUES(?,?,?,0,?,?,?,?,?)`, sample.title, sample.status, sample.color, now, now, now,
			when(sample.status == "focus", now), when(sample.status == "done", now))
		for i, step := range sample.steps {
			s.addStep(id, step, i, sample.status == "done", now)
		}
		s.event(id, "created", nil, sample.status, "seed", now)
	}
}
