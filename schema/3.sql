ALTER TABLE tasks ADD COLUMN repeat TEXT CHECK (repeat IS NULL OR repeat IN ('daily','weekdays','weekly'));
ALTER TABLE tasks ADD COLUMN repeat_target TEXT CHECK (repeat_target IS NULL OR repeat_target IN ('quick','next','inbox'));
ALTER TABLE tasks ADD COLUMN available_on TEXT;
CREATE INDEX idx_tasks_available ON tasks(available_on) WHERE available_on IS NOT NULL;
