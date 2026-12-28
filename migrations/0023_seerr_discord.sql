-- The Discord IDs Seerr users have in their notification settings, rebuilt on
-- every sync. They're only suggestions: a link is made in discord_users when an
-- admin confirms one. name is Discord's, ” if it couldn't be asked.
CREATE TABLE seerr_discord (
    seerr_user_id INTEGER NOT NULL REFERENCES users (seerr_user_id) ON DELETE CASCADE,
    discord_id    TEXT NOT NULL,
    name          TEXT NOT NULL,
    PRIMARY KEY (seerr_user_id, discord_id)
);
