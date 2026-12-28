package arr

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// HistoryRecord is one history entry about a download: a grab or an import.
type HistoryRecord struct {
	DownloadID string    `json:"downloadId"`
	EventType  string    `json:"eventType"`
	Date       time.Time `json:"date"`
	Movie      *struct {
		TmdbID int64 `json:"tmdbId"`
	} `json:"movie"` // Radarr
	Series *struct {
		TvdbID int64 `json:"tvdbId"`
	} `json:"series"` // Sonarr
	Episode *struct {
		SeasonNumber  int `json:"seasonNumber"`
		EpisodeNumber int `json:"episodeNumber"`
	} `json:"episode"`
}

// HistorySince lists what happened since a time. Radarr and Sonarr drop a
// movie's or series' history when it's removed.
func (c *Client) HistorySince(ctx context.Context, since time.Time) ([]HistoryRecord, error) {
	q := url.Values{"date": {since.UTC().Format(time.RFC3339)}, "includeMovie": {"true"}, "includeSeries": {"true"}, "includeEpisode": {"true"}}
	var out []HistoryRecord
	err := c.call(ctx, http.MethodGet, "/api/v3/history/since?"+q.Encode(), nil, &out)
	return out, err
}

// DownloadCategories lists the categories this app files its downloads under.
func (c *Client) DownloadCategories(ctx context.Context) ([]string, error) {
	var clients []struct {
		Fields []struct {
			Name  string `json:"name"`
			Value any    `json:"value"`
		} `json:"fields"`
	}
	if err := c.call(ctx, http.MethodGet, "/api/v3/downloadclient", nil, &clients); err != nil {
		return nil, err
	}
	var out []string
	for _, cl := range clients {
		for _, f := range cl.Fields {
			if v, ok := f.Value.(string); ok && v != "" && strings.HasSuffix(f.Name, "Category") {
				out = append(out, v)
			}
		}
	}
	return out, nil
}
