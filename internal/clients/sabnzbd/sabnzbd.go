// Package sabnzbd reads SABnzbd's queue and history and drops history entries.
// It never deletes files: the API only does that for failed jobs.
package sabnzbd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/httpjson"
)

// Client calls one SABnzbd server.
type Client struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
}

// Job is one history entry. Storage is where SABnzbd put the finished files.
type Job struct {
	ID       string `json:"nzo_id"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Status   string `json:"status"` // "Completed", "Failed" or a post-processing step
	Storage  string `json:"storage"`
	Bytes    int64  `json:"bytes"`
}

func (c *Client) get(ctx context.Context, q url.Values, out any) error {
	q.Set("output", "json")
	q.Set("apikey", c.APIKey)
	return httpjson.Do(ctx, c.HTTP, "sabnzbd", http.MethodGet, strings.TrimRight(c.BaseURL, "/")+"/api?"+q.Encode(), nil, nil, out)
}

// History lists the whole history, archived entries included: Radarr and
// Sonarr archive what they're done with, and its files can still be there.
func (c *Client) History(ctx context.Context) ([]Job, error) {
	var all []Job
	for _, archive := range []string{"0", "1"} {
		var out struct {
			History *struct {
				Slots []Job `json:"slots"`
			} `json:"history"`
			Error string `json:"error"`
		}
		if err := c.get(ctx, url.Values{"mode": {"history"}, "archive": {archive}, "limit": {"100000"}}, &out); err != nil {
			return nil, err
		}
		// A wrong key is a 200 with an error, which mustn't read as no history.
		if out.History == nil {
			return nil, fmt.Errorf("sabnzbd: history: %s", out.Error)
		}
		all = append(all, out.History.Slots...)
	}
	return all, nil
}

// CategoryDirs lists each category's folder as configured: relative to the
// completed folder or a full path, and possibly ending in "*".
func (c *Client) CategoryDirs(ctx context.Context) ([]string, error) {
	var out struct {
		Config *struct {
			Categories []struct {
				Name string `json:"name"`
				Dir  string `json:"dir"`
			} `json:"categories"`
		} `json:"config"`
		Error string `json:"error"`
	}
	if err := c.get(ctx, url.Values{"mode": {"get_config"}, "section": {"categories"}}, &out); err != nil {
		return nil, err
	}
	if out.Config == nil {
		return nil, fmt.Errorf("sabnzbd: categories: %s", out.Error)
	}
	var dirs []string
	for _, cat := range out.Config.Categories {
		dirs = append(dirs, cat.Name, cat.Dir)
	}
	return dirs, nil
}

// Forget removes one entry from the history.
func (c *Client) Forget(ctx context.Context, id string) error {
	// These names would take many entries at once.
	if id == "" || id == "all" || id == "failed" || id == "completed" || strings.Contains(id, ",") {
		return errors.New("sabnzbd: delete needs one job's ID")
	}
	var out struct {
		Status bool   `json:"status"`
		Error  string `json:"error"`
	}
	if err := c.get(ctx, url.Values{"mode": {"history"}, "name": {"delete"}, "value": {id}, "archive": {"0"}}, &out); err != nil {
		return err
	}
	if !out.Status {
		return fmt.Errorf("sabnzbd: delete: %s", out.Error)
	}
	return nil
}
