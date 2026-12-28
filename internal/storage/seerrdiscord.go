package storage

import (
	"context"
	"database/sql"
	"time"
)

// SeerrDiscord is a Discord ID Seerr holds for one of its users. Name is the
// account's name on Discord, "" if unknown.
type SeerrDiscord struct {
	SeerrID   int64
	SeerrName string
	DiscordID string
	Name      string
}

// ReplaceSeerrDiscord makes the suggestions exactly ds.
func (db *DB) ReplaceSeerrDiscord(ctx context.Context, ds []SeerrDiscord) error {
	return db.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM seerr_discord`); err != nil {
			return err
		}
		for _, d := range ds {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO seerr_discord (seerr_user_id, discord_id, name) VALUES (?, ?, ?)`,
				d.SeerrID, d.DiscordID, d.Name); err != nil {
				return err
			}
		}
		return nil
	})
}

// DiscordSuggestions lists what waits for an admin to confirm: Seerr's IDs for
// Discord accounts that aren't linked to anyone. A link already made wins.
func (db *DB) DiscordSuggestions(ctx context.Context) ([]SeerrDiscord, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT s.seerr_user_id, u.display_name, s.discord_id, coalesce(d.name, s.name)
		FROM seerr_discord s JOIN users u ON u.seerr_user_id = s.seerr_user_id
		LEFT JOIN discord_users d ON d.discord_id = s.discord_id
		WHERE d.seerr_user_id IS NULL
		ORDER BY u.display_name COLLATE NOCASE, s.discord_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []SeerrDiscord
	for rows.Next() {
		var d SeerrDiscord
		if err := rows.Scan(&d.SeerrID, &d.SeerrName, &d.DiscordID, &d.Name); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ConfirmDiscord makes a suggested link. found is false if Seerr no longer
// suggests it or the account has been linked since.
func (db *DB) ConfirmDiscord(ctx context.Context, discordID string, seerrID int64) (found bool, err error) {
	err = db.tx(ctx, func(tx *sql.Tx) error {
		// Someone who never pressed a button has no row yet; the ID stands in
		// for a name Discord didn't give, until their first press.
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO discord_users (discord_id, name, first_seen)
			SELECT discord_id, coalesce(nullif(name, ''), discord_id), ? FROM seerr_discord WHERE discord_id = ? AND seerr_user_id = ?`,
			time.Now().Unix(), discordID, seerrID); err != nil {
			return err
		}
		var ok bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM seerr_discord s JOIN discord_users d ON d.discord_id = s.discord_id
			WHERE s.discord_id = ? AND s.seerr_user_id = ? AND d.seerr_user_id IS NULL)`, discordID, seerrID).Scan(&ok); err != nil || !ok {
			return err
		}
		found, err = linkDiscord(ctx, tx, discordID, seerrID)
		return err
	})
	return found && err == nil, err
}
