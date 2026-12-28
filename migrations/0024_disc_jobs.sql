-- Titles being made into episode files from disc images, one row each. The
-- converter does the encoding; this follows it through to Sonarr's import.
CREATE TABLE disc_jobs (
    id          TEXT PRIMARY KEY,
    disc        TEXT NOT NULL,
    title       INTEGER NOT NULL,
    series_id   INTEGER NOT NULL,
    episode_ids TEXT NOT NULL,
    label       TEXT NOT NULL,
    state       TEXT NOT NULL CHECK (state IN ('converting', 'importing', 'done', 'failed')),
    percent     INTEGER NOT NULL DEFAULT 0,
    error       TEXT NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL
);

CREATE TRIGGER disc_jobs_insert_changed AFTER INSERT ON disc_jobs BEGIN
    UPDATE changes SET version = version + 1;
END;

CREATE TRIGGER disc_jobs_update_changed AFTER UPDATE ON disc_jobs BEGIN
    UPDATE changes SET version = version + 1;
END;

CREATE TRIGGER disc_jobs_delete_changed AFTER DELETE ON disc_jobs BEGIN
    UPDATE changes SET version = version + 1;
END;
