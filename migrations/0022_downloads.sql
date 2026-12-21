-- Which movie or episodes each download was for. Radarr and Sonarr drop this
-- when the movie or series is removed, so it's copied while it's there.
CREATE TABLE download_grabs (
    download_id TEXT NOT NULL, -- lower case
    app         TEXT NOT NULL,
    ext_id      INTEGER NOT NULL, -- TMDB ID in Radarr, TVDB ID in Sonarr
    season      INTEGER NOT NULL,
    episode     INTEGER NOT NULL,
    PRIMARY KEY (download_id, app, ext_id, season, episode)
);

-- Removals an admin approved that wait for the torrent's share limit.
CREATE TABLE download_approvals (
    subject     TEXT PRIMARY KEY,
    who         TEXT NOT NULL,
    approved_at INTEGER NOT NULL
);
