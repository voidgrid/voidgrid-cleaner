-- Whether a disc job may replace files that are already there.
ALTER TABLE disc_jobs ADD COLUMN replace_file INTEGER NOT NULL DEFAULT 0;
