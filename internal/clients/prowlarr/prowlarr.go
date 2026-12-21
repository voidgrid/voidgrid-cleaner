// Package prowlarr reads which indexers Prowlarr has switched off (API v1).
package prowlarr

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/httpjson"
)

// Client calls one Prowlarr server.
type Client struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	return httpjson.Do(ctx, c.HTTP, "prowlarr", http.MethodGet, strings.TrimRight(c.BaseURL, "/")+path,
		http.Header{"X-Api-Key": {c.APIKey}}, nil, out)
}

// Failing is an indexer Prowlarr has switched off for a while after failures.
// Its status call lists only those (GetBlockedProviders in Prowlarr's source).
type Failing struct {
	ID             int
	Name           string
	DisabledTill   time.Time
	InitialFailure time.Time
	LastFailure    time.Time
}

// Failing lists the enabled indexers Prowlarr has switched off. One the user
// disabled isn't failing, whatever its status says.
func (c *Client) Failing(ctx context.Context) ([]Failing, error) {
	var indexers []struct {
		ID     int    `json:"id"`
		Name   string `json:"name"`
		Enable bool   `json:"enable"`
	}
	if err := c.get(ctx, "/api/v1/indexer", &indexers); err != nil {
		return nil, err
	}
	var statuses []struct {
		IndexerID      int        `json:"indexerId"`
		DisabledTill   *time.Time `json:"disabledTill"`
		InitialFailure *time.Time `json:"initialFailure"`
		MostRecent     *time.Time `json:"mostRecentFailure"`
	}
	if err := c.get(ctx, "/api/v1/indexerstatus", &statuses); err != nil {
		return nil, err
	}
	names := map[int]string{}
	enabled := map[int]bool{}
	for _, i := range indexers {
		names[i.ID], enabled[i.ID] = i.Name, i.Enable
	}
	var out []Failing
	for _, s := range statuses {
		name, known := names[s.IndexerID]
		if !known || !enabled[s.IndexerID] {
			continue
		}
		f := Failing{ID: s.IndexerID, Name: name}
		if s.DisabledTill != nil {
			f.DisabledTill = *s.DisabledTill
		}
		if s.InitialFailure != nil {
			f.InitialFailure = *s.InitialFailure
		}
		if s.MostRecent != nil {
			f.LastFailure = *s.MostRecent
		}
		out = append(out, f)
	}
	return out, nil
}
