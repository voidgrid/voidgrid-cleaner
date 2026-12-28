-- Disc jobs can be movies (movie_id set, no series or episodes), and can belong
-- to a stuck download, which is removed once everything in it is imported.
ALTER TABLE disc_jobs ADD COLUMN movie_id INTEGER NOT NULL DEFAULT 0;
ALTER TABLE disc_jobs ADD COLUMN download_id TEXT NOT NULL DEFAULT '';
