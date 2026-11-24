CREATE TABLE tasks_v2 (
      id                INTEGER PRIMARY KEY AUTOINCREMENT,
      title             TEXT NOT NULL,
      status            TEXT NOT NULL DEFAULT 'inbox'
                        CHECK (status IN ('inbox','quick','next','focus','done','someday')),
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
    INSERT INTO tasks_v2 (id, title, status, color, position, created_at, updated_at,
                          status_changed_at, started_at, completed_at, archived_at, deleted_at)
      SELECT id, title, status, color, position, created_at, updated_at,
             status_changed_at, started_at, completed_at, archived_at, deleted_at FROM tasks;
    DROP TABLE tasks;
    ALTER TABLE tasks_v2 RENAME TO tasks;
    CREATE INDEX idx_tasks_status ON tasks(status, position);
