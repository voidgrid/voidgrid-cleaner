package storage

import (
	"context"
	"database/sql"
	"time"
)

// Grab is one movie or episode a download was for.
type Grab struct {
	DownloadID, App string
	ExtID           int64
	Season, Episode int
}

// SaveGrabs adds what's new, in one transaction.
func (db *DB) SaveGrabs(ctx context.Context, grabs []Grab) error {
	return db.tx(ctx, func(tx *sql.Tx) error {
		for _, g := range grabs {
			if _, err := tx.ExecContext(ctx, `INSERT INTO download_grabs (download_id, app, ext_id, season, episode)
				VALUES (lower(?), ?, ?, ?, ?) ON CONFLICT DO NOTHING`, g.DownloadID, g.App, g.ExtID, g.Season, g.Episode); err != nil {
				return err
			}
		}
		return nil
	})
}

// Grabs lists every grab, by download ID in lower case.
func (db *DB) Grabs(ctx context.Context) (map[string][]Grab, error) {
	rows, err := db.QueryContext(ctx, `SELECT download_id, app, ext_id, season, episode FROM download_grabs`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]Grab{}
	for rows.Next() {
		var g Grab
		if err := rows.Scan(&g.DownloadID, &g.App, &g.ExtID, &g.Season, &g.Episode); err != nil {
			return nil, err
		}
		out[g.DownloadID] = append(out[g.DownloadID], g)
	}
	return out, rows.Err()
}

// ApproveDownload records a removal that has to wait.
func (db *DB) ApproveDownload(ctx context.Context, subject, who string) error {
	_, err := db.ExecContext(ctx, `INSERT INTO download_approvals (subject, who, approved_at) VALUES (?, ?, ?)
		ON CONFLICT (subject) DO UPDATE SET who = excluded.who, approved_at = excluded.approved_at`, subject, who, time.Now().Unix())
	return err
}

// DownloadApprovals lists the waiting removals: who approved each subject.
func (db *DB) DownloadApprovals(ctx context.Context) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT subject, who FROM download_approvals`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var s, who string
		if err := rows.Scan(&s, &who); err != nil {
			return nil, err
		}
		out[s] = who
	}
	return out, rows.Err()
}

// ForgetDownloadApproval drops one, once done or cancelled.
func (db *DB) ForgetDownloadApproval(ctx context.Context, subject string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM download_approvals WHERE subject = ?`, subject)
	return err
}
