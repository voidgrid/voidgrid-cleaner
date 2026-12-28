package storage

import (
	"context"
	"encoding/json"
	"time"
)

// Disc job states.
const (
	DiscConverting = "converting"
	DiscImporting  = "importing"
	DiscDone       = "done"
	DiscFailed     = "failed"
)

// DiscJob is one title of a disc image on its way to being episodes.
type DiscJob struct {
	ID         string
	Disc       string
	Title      int
	SeriesID   int64 // 0 for a movie
	MovieID    int64
	DownloadID string // the stuck download the disc is in, if any
	Replace    bool   // files already there may be replaced
	EpisodeIDs []int64
	Label      string // e.g. "Show S01E02"
	State      string
	Percent    int
	Error      string
	CreatedAt  int64
}

// AddDiscJob records a job as converting.
func (db *DB) AddDiscJob(ctx context.Context, j DiscJob) error {
	eps, err := json.Marshal(j.EpisodeIDs)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO disc_jobs (id, disc, title, series_id, episode_ids, label, state, created_at, movie_id, download_id, replace_file)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, j.ID, j.Disc, j.Title, j.SeriesID, string(eps), j.Label, DiscConverting, time.Now().Unix(), j.MovieID, j.DownloadID, j.Replace)
	return err
}

// SetDiscJob records how a job is going. Nothing is written if nothing changed,
// so open pages only refresh when there's something new.
func (db *DB) SetDiscJob(ctx context.Context, id, state string, percent int, msg string) error {
	_, err := db.ExecContext(ctx, `UPDATE disc_jobs SET state = ?, percent = ?, error = ?
		WHERE id = ? AND (state <> ? OR percent <> ? OR error <> ?)`, state, percent, msg, id, state, percent, msg)
	return err
}

// DiscJobs lists jobs, newest first.
func (db *DB) DiscJobs(ctx context.Context, limit int) ([]DiscJob, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, disc, title, series_id, episode_ids, label, state, percent, error, created_at, movie_id, download_id, replace_file
		FROM disc_jobs ORDER BY state IN ('converting', 'importing') DESC, created_at DESC, label LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []DiscJob
	for rows.Next() {
		var j DiscJob
		var eps string
		if err := rows.Scan(&j.ID, &j.Disc, &j.Title, &j.SeriesID, &eps, &j.Label, &j.State, &j.Percent, &j.Error, &j.CreatedAt, &j.MovieID, &j.DownloadID, &j.Replace); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(eps), &j.EpisodeIDs); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}
