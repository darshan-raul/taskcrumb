package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var statuses = []string{"inbox", "quick", "next", "focus", "done", "someday"}
var colors = []string{"amber", "cyan", "emerald", "violet", "rose"}
var themes = []string{"coral", "amber", "cyan", "mint", "violet", "mono"}
var repeats = []string{"daily", "weekdays", "weekly"}
var repeatTargets = []string{"quick", "next", "inbox"}
var okResult = row{"ok": true}

func textValue(value any) string { result, _ := value.(string); return result }
func required(b row, key string, limit int) string {
	value := strings.TrimSpace(textValue(b[key]))
	if value == "" {
		reject(400, fmt.Sprintf("'%s' must be a non-empty string", key))
	}
	if utf8.RuneCountInString(value) > limit {
		reject(400, fmt.Sprintf("'%s' is longer than %d characters", key, limit))
	}
	return value
}
func limitText(value string, limit int) string {
	for pos := range value {
		if limit == 0 {
			return value[:pos]
		}
		limit--
	}
	return value
}
func integer(b row, key string) *int {
	if b[key] == nil {
		return nil
	}
	f, ok := b[key].(float64)
	if !ok || f < -0x1p63 || f >= 0x1p63 {
		reject(400, fmt.Sprintf("'%s' must be a number", key))
	}
	n := int(f)
	return &n
}
func intDefault(value any, fallback int) int {
	switch v := value.(type) {
	case float64:
		return int(v)
	case int:
		return v
	default:
		return fallback
	}
}
func truth(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0
	case int64:
		return v != 0
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	default:
		return true
	}
}

func (s *store) board() row {
	moved := []row{}
	surfaced := []row{}
	s.tx(func() {
		now := timestamp()
		for _, due := range s.query("SELECT id,title,status FROM tasks WHERE deleted_at IS NULL AND archived_at IS NULL AND available_on IS NOT NULL AND available_on <= date('now','localtime') ORDER BY available_on,id") {
			id := due["id"].(int64)
			status := due["status"].(string)
			s.exec("UPDATE tasks SET available_on=NULL,status_changed_at=?,updated_at=? WHERE id=?", now, now, id)
			s.rank(s.column(status, -1), false)
			s.event(id, "surfaced", status, status, "scheduled", now)
			surfaced = append(surfaced, due)
		}
		days := intDefault(s.settings()["someday_days"], 7)
		if days <= 0 {
			return
		}
		for _, task := range s.query("SELECT id,title FROM tasks WHERE status='inbox' AND "+live+
			" AND julianday('now')-julianday(MAX(status_changed_at,updated_at))>? ORDER BY position", days) {
			id := task["id"].(int64)
			s.place(id, "someday", nil, now)
			s.event(id, "auto_someday", "inbox", "someday", fmt.Sprintf("untouched > %dd", days), now)
			moved = append(moved, task)
		}
	})
	tasks := s.query("SELECT t.*, COALESCE((SELECT SUM(seconds) FROM time_logs WHERE task_id=t.id),0) AS spent_seconds FROM tasks t WHERE " + live + " ORDER BY status,position,id")
	upcoming := s.query("SELECT t.*, 0 AS spent_seconds FROM tasks t WHERE deleted_at IS NULL AND archived_at IS NULL AND available_on > date('now','localtime') ORDER BY available_on,id")
	steps := map[int64][]row{}
	for _, step := range s.query("SELECT s.* FROM micro_steps s JOIN tasks t ON t.id=s.task_id WHERE t.deleted_at IS NULL AND t.archived_at IS NULL ORDER BY s.task_id,s.sort_order,s.id") {
		id := step["task_id"].(int64)
		steps[id] = append(steps[id], step)
	}
	for _, list := range [][]row{tasks, upcoming} {
		for _, task := range list {
			slist := steps[task["id"].(int64)]
			if slist == nil {
				slist = []row{}
			}
			task["steps"] = slist
		}
	}
	return row{"tasks": tasks, "upcoming": upcoming, "surfaced": surfaced, "auto_someday": moved, "stats": s.stats(), "settings": s.settings(), "status": s.status()}
}
func (s *store) stats() row {
	today := s.one("SELECT date('now','localtime')").(string)
	result := row{
		"today":               today,
		"done_today":          s.one("SELECT COUNT(*) FROM tasks WHERE deleted_at IS NULL AND date(completed_at,'localtime')=?", today),
		"done_week":           s.one("SELECT COUNT(*) FROM tasks WHERE deleted_at IS NULL AND date(completed_at,'localtime')>=date(?,'-6 days')", today),
		"steps_today":         s.one("SELECT COUNT(*) FROM micro_steps WHERE date(done_at,'localtime')=?", today),
		"focus_seconds_today": s.one("SELECT COALESCE(SUM(seconds),0) FROM time_logs WHERE kind='focus' AND date(started_at,'localtime')=?", today),
		"archived":            s.one("SELECT COUNT(*) FROM tasks WHERE deleted_at IS NULL AND archived_at IS NOT NULL"),
		"quick_today": s.one(`SELECT COUNT(DISTINCT e.task_id) FROM task_events e JOIN tasks t ON t.id=e.task_id
   WHERE e.event='moved' AND e.from_status='quick' AND e.to_status='done' AND date(e.at,'localtime')=?
   AND t.status='done' AND t.deleted_at IS NULL`, today),
	}
	days := map[string]bool{}
	for _, r := range s.query("SELECT DISTINCT date(completed_at,'localtime') AS day FROM tasks WHERE completed_at IS NOT NULL AND deleted_at IS NULL") {
		days[textValue(r["day"])] = true
	}
	day, _ := time.Parse(time.DateOnly, today)
	if !days[today] {
		day = day.AddDate(0, 0, -1)
	}
	streak := 0
	for days[day.Format(time.DateOnly)] {
		streak++
		day = day.AddDate(0, 0, -1)
	}
	result["streak_days"] = streak
	return result
}

func nextAvailableDate(today, repeat string) string {
	day, err := time.Parse(time.DateOnly, today)
	if err != nil {
		day = time.Now().UTC()
	}
	switch repeat {
	case "daily":
		day = day.AddDate(0, 0, 1)
	case "weekdays":
		day = day.AddDate(0, 0, 1)
		for day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
			day = day.AddDate(0, 0, 1)
		}
	case "weekly":
		day = day.AddDate(0, 0, 7)
	}
	return day.Format(time.DateOnly)
}

func defaultRepeatTarget(status string) string {
	if status == "quick" {
		return "quick"
	}
	return "next"
}

func (s *store) create(b row, now string) row {
	title := required(b, "title", 500)
	color := textValue(b["color"])
	if !slices.Contains(colors, color) {
		color = "amber"
	}
	status := "inbox"
	if value, present := b["status"]; present {
		status = textValue(value)
	}
	if status != "inbox" && status != "quick" {
		reject(400, "new tasks go to 'inbox' or 'quick'")
	}
	var repeat, repeatTarget any
	if r := textValue(b["repeat"]); r != "" {
		if !slices.Contains(repeats, r) {
			reject(400, "repeat must be daily, weekdays, or weekly")
		}
		repeat = r
		rt := textValue(b["repeat_target"])
		if rt == "" {
			rt = defaultRepeatTarget(status)
		} else if !slices.Contains(repeatTargets, rt) {
			reject(400, "repeat_target must be quick, next, or inbox")
		}
		repeatTarget = rt
	}
	var steps []any
	if truth(b["steps"]) {
		var ok bool
		steps, ok = b["steps"].([]any)
		if !ok || len(steps) > 100 {
			reject(400, "'steps' must be a list")
		}
	}
	pos := 0
	if status == "inbox" {
		s.exec("UPDATE tasks SET position=position+1 WHERE status='inbox' AND " + live)
	} else {
		pos = len(s.column("quick", -1))
	}
	id := s.exec("INSERT INTO tasks(title,status,color,position,created_at,updated_at,status_changed_at,repeat,repeat_target) VALUES(?,?,?,?,?,?,?,?,?)", title, status, color, pos, now, now, now, repeat, repeatTarget)
	pos = 0
	for _, value := range steps {
		text := strings.TrimSpace(textValue(value))
		if text != "" {
			s.addStep(id, limitText(text, 500), pos, false, now)
			pos++
		}
	}
	s.event(id, "created", nil, status, nil, now)
	return row{"id": id}
}

func (s *store) editTask(id int64, b row, now string) {
	t := s.activeTask(id)
	if _, ok := b["title"]; ok {
		s.exec("UPDATE tasks SET title=? WHERE id=?", required(b, "title", 500), id)
	}
	if value, ok := b["color"]; ok {
		color := textValue(value)
		if !slices.Contains(colors, color) {
			reject(400, "unknown color")
		}
		s.exec("UPDATE tasks SET color=? WHERE id=?", color, id)
	}
	if value, ok := b["repeat"]; ok {
		r := textValue(value)
		if r == "" {
			s.exec("UPDATE tasks SET repeat=NULL,repeat_target=NULL WHERE id=?", id)
		} else {
			if !slices.Contains(repeats, r) {
				reject(400, "repeat must be daily, weekdays, or weekly")
			}
			rt := textValue(t["repeat_target"])
			if _, hasTarget := b["repeat_target"]; hasTarget {
				rt = textValue(b["repeat_target"])
			}
			if rt == "" {
				rt = defaultRepeatTarget(textValue(t["status"]))
			} else if !slices.Contains(repeatTargets, rt) {
				reject(400, "repeat_target must be quick, next, or inbox")
			}
			s.exec("UPDATE tasks SET repeat=?,repeat_target=? WHERE id=?", r, rt, id)
		}
	} else if value, ok := b["repeat_target"]; ok {
		rt := textValue(value)
		if rt == "" {
			s.exec("UPDATE tasks SET repeat_target=NULL WHERE id=?", id)
		} else {
			if !slices.Contains(repeatTargets, rt) {
				reject(400, "repeat_target must be quick, next, or inbox")
			}
			s.exec("UPDATE tasks SET repeat_target=? WHERE id=?", rt, id)
		}
	}
	s.touch(id, now)
}
func (s *store) move(id int64, b row, now string) row {
	status := textValue(b["status"])
	if !slices.Contains(statuses, status) {
		reject(400, "status must be one of "+strings.Join(statuses, ", "))
	}
	index := integer(b, "index")
	task := s.task(id)
	from := task["status"].(string)
	previous := slices.Index(s.column(from, -1), id)
	bumped := []int64{}
	if status == "focus" {
		bumped = s.bumpFocus(id, now)
	}
	s.place(id, status, index, now)
	res := row{"from": from, "from_index": previous, "bumped": bumped}
	if status == "done" && from != "done" {
		if repeat := textValue(task["repeat"]); repeat != "" {
			target := textValue(task["repeat_target"])
			if !slices.Contains(repeatTargets, target) {
				target = defaultRepeatTarget(from)
			}
			today := s.one("SELECT date('now','localtime')").(string)
			nextDate := nextAvailableDate(today, repeat)
			pos := len(s.column(target, -1))
			spawnedID := s.exec(`INSERT INTO tasks(title,status,color,position,created_at,updated_at,status_changed_at,repeat,repeat_target,available_on)
        VALUES(?,?,?,?,?,?,?,?,?,?)`,
				task["title"], target, task["color"], pos, now, now, now, repeat, target, nextDate)
			for i, step := range s.query("SELECT step_text FROM micro_steps WHERE task_id=? ORDER BY sort_order,id", id) {
				s.addStep(spawnedID, textValue(step["step_text"]), i, false, now)
			}
			s.exec("UPDATE tasks SET repeat=NULL,repeat_target=NULL WHERE id=?", id)
			s.event(spawnedID, "routine_spawned", from, target, repeat+" -> "+nextDate, now)
			res["spawned_id"] = spawnedID
			res["repeat"] = repeat
			res["repeat_target"] = target
			res["available_on"] = nextDate
		}
	}
	return res
}
func (s *store) surfaceRoutine(id int64, now string) {
	t := s.activeTask(id)
	if textValue(t["available_on"]) == "" {
		return
	}
	status := t["status"].(string)
	s.exec("UPDATE tasks SET available_on=NULL,status_changed_at=?,updated_at=? WHERE id=?", now, now, id)
	s.rank(s.column(status, -1), false)
	s.event(id, "surfaced", status, status, "manual", now)
}
func (s *store) deleteTask(id int64, now string) {
	status := s.activeTask(id)["status"].(string)
	s.exec("UPDATE tasks SET deleted_at=?,updated_at=? WHERE id=?", now, now, id)
	s.event(id, "deleted", status, nil, nil, now)
	s.rank(s.column(status, -1), false)
}
func (s *store) restore(id int64, now string) {
	value := s.one("SELECT status FROM tasks WHERE id=? AND deleted_at IS NOT NULL", id)
	if value == nil {
		reject(404, fmt.Sprintf("deleted task #%d not found", id))
	}
	status := value.(string)
	s.exec("UPDATE tasks SET deleted_at=NULL,updated_at=? WHERE id=?", now, id)
	if status == "focus" {
		s.bumpFocus(id, now)
	}
	s.rank(s.column(status, -1), false)
	s.event(id, "restored", nil, status, nil, now)
}
func (s *store) archive(now string) row {
	ids := s.column("done", -1)
	for _, id := range ids {
		s.exec("UPDATE tasks SET archived_at=? WHERE id=?", now, id)
		s.event(id, "archived", "done", "done", nil, now)
	}
	return row{"ids": ids}
}
func (s *store) unarchive(b row, now string) {
	values, ok := b["ids"].([]any)
	if !ok {
		reject(400, "'ids' must be a list of integers")
	}
	for _, value := range values {
		n, ok := value.(float64)
		if !ok || n < -0x1p63 || n >= 0x1p63 || float64(int64(n)) != n {
			reject(400, "'ids' must be a list of integers")
		}
		id := int64(n)
		if s.one("SELECT id FROM tasks WHERE id=? AND deleted_at IS NULL AND archived_at IS NOT NULL", id) == nil {
			continue
		}
		s.exec("UPDATE tasks SET archived_at=NULL WHERE id=? AND deleted_at IS NULL", id)
		s.event(id, "unarchived", "done", "done", nil, now)
	}
	s.rank(s.column("done", -1), false)
}
func (s *store) trim(now string) row {
	order := s.column("next", -1)
	overflow := order[max(0, min(len(order), intDefault(s.settings()["next_cap"], 3))):]
	for i, id := range overflow {
		s.place(id, "inbox", &i, now)
	}
	return row{"ids": overflow}
}

func (s *store) insertStep(task int64, b row, now string) row {
	text := required(b, "text", 500)
	before, index := integer(b, "before_step_id"), integer(b, "index")
	s.task(task)
	order := s.steps(task)
	pos := len(order)
	if index != nil {
		pos = max(0, min(*index, len(order)))
	}
	if before != nil {
		if i := slices.Index(order, int64(*before)); i >= 0 {
			pos = i
		}
	}
	id := s.addStep(task, text, pos, truth(b["is_done"]), now)
	s.rank(slices.Insert(order, pos, id), true)
	s.touch(task, now)
	return row{"id": id}
}
func (s *store) editStep(id int64, b row, now string) row {
	step := s.step(id)
	task := step["task_id"].(int64)
	if _, ok := b["text"]; ok {
		s.exec("UPDATE micro_steps SET step_text=? WHERE id=?", required(b, "text", 500), id)
	}
	if value, ok := b["is_done"]; ok {
		done := truth(value)
		if int64(bit(done)) != step["is_done"] {
			s.exec("UPDATE micro_steps SET is_done=?,done_at=? WHERE id=?", bit(done), when(done, now), id)
			event := "step_undone"
			if done {
				event = "step_done"
			}
			s.event(task, event, nil, nil, step["step_text"], now)
		}
	}
	s.touch(task, now)
	return row{"ok": true, "task_id": task, "remaining": s.one("SELECT COUNT(*) FROM micro_steps WHERE task_id=? AND is_done=0", task)}
}
func (s *store) moveStep(id int64, b row, now string) {
	direction := integer(b, "direction")
	if direction == nil || (*direction != -1 && *direction != 1) {
		reject(400, "'direction' must be -1 or 1")
	}
	task := s.step(id)["task_id"].(int64)
	order := s.steps(task)
	i := slices.Index(order, id)
	j := i + *direction
	if j >= 0 && j < len(order) {
		order[i], order[j] = order[j], order[i]
		s.rank(order, true)
		s.touch(task, now)
	}
}
func (s *store) deleteStep(id int64, now string) row {
	step := s.step(id)
	task := step["task_id"].(int64)
	order := s.steps(task)
	index := slices.Index(order, id)
	s.exec("DELETE FROM micro_steps WHERE id=?", id)
	s.rank(slices.Delete(order, index, index+1), true)
	s.touch(task, now)
	return row{"step": step, "index": index}
}

func (s *store) timeLog(b row) row {
	kind := textValue(b["kind"])
	if kind != "focus" && kind != "mindful" {
		reject(400, "kind must be focus or mindful")
	}
	seconds := integer(b, "seconds")
	if seconds == nil || *seconds < 0 || *seconds > 86400 {
		reject(400, "'seconds' must be between 0 and 86400")
	}
	started := required(b, "started_at", 40)
	ended := required(b, "ended_at", 40)
	var task, step, planned any
	if id := integer(b, "task_id"); id != nil {
		task = s.one("SELECT id FROM tasks WHERE id=?", *id)
	}
	if id := integer(b, "step_id"); id != nil {
		step = s.one("SELECT id FROM micro_steps WHERE id=?", *id)
	}
	if n := integer(b, "planned_seconds"); n != nil {
		planned = *n
	}
	id := s.exec("INSERT INTO time_logs(task_id,step_id,kind,started_at,ended_at,seconds,planned_seconds,completed) VALUES(?,?,?,?,?,?,?,?)", task, step, kind, started, ended, *seconds, planned, bit(truth(b["completed"])))
	return row{"id": id}
}

var settingLimits = map[string][2]int{
	"someday_days": {0, 365}, "next_cap": {1, 10}, "timer_minutes": {1, 60}, "chime_minutes": {0, 120},
	"quick_minutes": {1, 15}, "quick_nag_days": {1, 30},
}

func (s *store) updateSettings(b row) row {
	for key, v := range b {
		switch defaults[key].(type) {
		case bool:
			v = truth(v)
		case string:
			if !slices.Contains(themes, textValue(v)) {
				reject(400, "unknown theme")
			}
		case float64:
			f, ok := v.(float64)
			if !ok {
				reject(400, "volume must be a number")
			}
			v = max(0, min(1, f))
		case int:
			f, ok := v.(float64)
			if !ok {
				reject(400, fmt.Sprintf("'%s' must be a number", key))
			}
			bounds := settingLimits[key]
			v = int(max(float64(bounds[0]), min(float64(bounds[1]), f)))
		default:
			reject(400, fmt.Sprintf("unknown setting '%s'", key))
		}
		raw, err := json.Marshal(v)
		check(err)
		s.exec("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", key, string(raw))
	}
	return s.settings()
}

func (s *store) firstOpenStepText(taskID int64) string {
	return textValue(s.one("SELECT step_text FROM micro_steps WHERE task_id=? AND is_done=0 ORDER BY sort_order,id LIMIT 1", taskID))
}

func (s *store) review() row {
	today := s.one("SELECT date('now','localtime')").(string)
	completed := s.query(`SELECT t.id,t.title,t.status,t.color,t.completed_at,t.archived_at,
    COALESCE((SELECT SUM(seconds) FROM time_logs WHERE task_id=t.id),0) AS spent_seconds
    FROM tasks t WHERE t.deleted_at IS NULL AND date(t.completed_at,'localtime')=?
    ORDER BY t.completed_at DESC, t.id DESC`, today)
	doneUnarchived := s.one("SELECT COUNT(*) FROM tasks WHERE status='done' AND " + live)
	var currentFocus any
	if focusRows := s.query("SELECT id,title,status,color FROM tasks WHERE status='focus' AND " + live + " ORDER BY position,id LIMIT 1"); len(focusRows) > 0 {
		f := focusRows[0]
		f["first_step"] = s.firstOpenStepText(f["id"].(int64))
		currentFocus = f
	}
	candidates := s.query(`SELECT id,title,status,color FROM tasks WHERE status IN ('next','quick','inbox') AND ` + live + `
    ORDER BY CASE status WHEN 'next' THEN 0 WHEN 'quick' THEN 1 ELSE 2 END, position, id LIMIT 6`)
	for _, c := range candidates {
		c["first_step"] = s.firstOpenStepText(c["id"].(int64))
	}
	return row{
		"today":           today,
		"stats":           s.stats(),
		"completed_today": completed,
		"done_unarchived": doneUnarchived,
		"current_focus":   currentFocus,
		"candidates":      candidates,
	}
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(strings.ToLower(s)) + "%"
}

func (s *store) history(q, scope string, limit int) row {
	if limit <= 0 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}
	var where string
	switch scope {
	case "done":
		where = "t.deleted_at IS NULL AND (t.status='done' OR t.archived_at IS NOT NULL)"
	case "all":
		where = "t.deleted_at IS NULL AND (t.available_on IS NULL OR t.available_on <= date('now','localtime'))"
	default:
		scope = "archived"
		where = "t.deleted_at IS NULL AND t.archived_at IS NOT NULL"
	}
	args := []any{}
	if needle := strings.TrimSpace(q); needle != "" {
		pat := escapeLike(needle)
		where += ` AND (LOWER(t.title) LIKE ? ESCAPE '\' OR EXISTS (SELECT 1 FROM micro_steps ms WHERE ms.task_id=t.id AND LOWER(ms.step_text) LIKE ? ESCAPE '\'))`
		args = append(args, pat, pat)
	}
	total := s.one("SELECT COUNT(*) FROM tasks t WHERE "+where, args...)
	queryArgs := append(slices.Clone(args), limit)
	tasks := s.query(`SELECT t.id,t.title,t.status,t.color,t.repeat,t.created_at,t.updated_at,t.completed_at,t.archived_at,
    COALESCE((SELECT SUM(seconds) FROM time_logs WHERE task_id=t.id),0) AS spent_seconds,
    (SELECT COUNT(*) FROM micro_steps WHERE task_id=t.id) AS step_count,
    (SELECT COUNT(*) FROM micro_steps WHERE task_id=t.id AND is_done=1) AS step_done_count
    FROM tasks t WHERE `+where+`
    ORDER BY COALESCE(t.archived_at,t.completed_at,t.updated_at) DESC, t.id DESC LIMIT ?`, queryArgs...)
	return row{"tasks": tasks, "total": total, "scope": scope}
}
