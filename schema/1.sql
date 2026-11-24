CREATE TABLE tasks (
      id                INTEGER PRIMARY KEY AUTOINCREMENT,
      title             TEXT NOT NULL,
      status            TEXT NOT NULL DEFAULT 'inbox'
                        CHECK (status IN ('inbox','next','focus','done','someday')),
      color             TEXT NOT NULL DEFAULT 'amber',
      position          INTEGER NOT NULL DEFAULT 0,
      created_at        TEXT NOT NULL,
      updated_at        TEXT NOT NULL,
      status_changed_at TEXT NOT NULL,
      started_at        TEXT,
      completed_at      TEXT,
      archived_at       TEXT,
      deleted_at        TEXT
    );
    CREATE INDEX idx_tasks_status ON tasks(status, position);

    CREATE TABLE micro_steps (
      id          INTEGER PRIMARY KEY AUTOINCREMENT,
      task_id     INTEGER NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
      step_text   TEXT NOT NULL,
      is_done     INTEGER NOT NULL DEFAULT 0 CHECK (is_done IN (0,1)),
      sort_order  INTEGER NOT NULL DEFAULT 0,
      created_at  TEXT NOT NULL,
      done_at     TEXT
    );
    CREATE INDEX idx_steps_task ON micro_steps(task_id, sort_order);

    -- Append-only history of everything that happens to a task.
    CREATE TABLE task_events (
      id          INTEGER PRIMARY KEY AUTOINCREMENT,
      task_id     INTEGER REFERENCES tasks(id) ON DELETE SET NULL,
      event       TEXT NOT NULL,
      from_status TEXT,
      to_status   TEXT,
      detail      TEXT,
      at          TEXT NOT NULL
    );
    CREATE INDEX idx_events_task ON task_events(task_id, at);

    CREATE TABLE time_logs (
      id              INTEGER PRIMARY KEY AUTOINCREMENT,
      task_id         INTEGER REFERENCES tasks(id) ON DELETE SET NULL,
      step_id         INTEGER REFERENCES micro_steps(id) ON DELETE SET NULL,
      kind            TEXT NOT NULL CHECK (kind IN ('focus','mindful')),
      started_at      TEXT NOT NULL,
      ended_at        TEXT NOT NULL,
      seconds         INTEGER NOT NULL,
      planned_seconds INTEGER,
      completed       INTEGER NOT NULL DEFAULT 0
    );
    CREATE INDEX idx_time_task ON time_logs(task_id);
    CREATE INDEX idx_time_started ON time_logs(started_at);

    CREATE TABLE settings (
      key   TEXT PRIMARY KEY,
      value TEXT NOT NULL
    );
