// Package tdarr reads failed and held files and their job reports from a Tdarr
// server, and requeues or approves them (API v2, checked against 3.10 and 3.11).
package tdarr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/httpjson"
)

// Client calls one Tdarr server. APIKey is only for a server with
// authentication on; empty sends none.
type Client struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
}

// The two jobs Tdarr runs, as its report names spell them.
const (
	Transcode   = "transcode"
	HealthCheck = "healthcheck"
)

// errorTable is Tdarr's name for each job's "error" list.
var errorTable = map[string]string{Transcode: "table3", HealthCheck: "table6"}

// File is one library file.
type File struct {
	Path        string `json:"file"`
	Name        string `json:"fileNameWithoutExtension"`
	FootprintID string `json:"footprintId"`
}

func (c *Client) post(ctx context.Context, path string, data, out any) error {
	hdr := http.Header{}
	if c.APIKey != "" {
		hdr.Set("x-api-key", c.APIKey)
	}
	return httpjson.Do(ctx, c.HTTP, "tdarr", http.MethodPost, strings.TrimRight(c.BaseURL, "/")+"/api/v2/"+path,
		hdr, map[string]any{"data": data}, out)
}

// Failed lists the files whose last job of this kind failed.
func (c *Client) Failed(ctx context.Context, job string) ([]File, error) {
	var out []File
	for {
		var page struct {
			Array      []File `json:"array"`
			TotalCount int    `json:"totalCount"`
		}
		if err := c.post(ctx, "client/status-tables", map[string]any{
			"start": len(out), "pageSize": 100, "filters": []any{}, "sorts": []any{},
			"opts": map[string]any{"table": errorTable[job]},
		}, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Array...)
		if len(page.Array) == 0 || len(out) >= page.TotalCount {
			return out, nil
		}
	}
}

// Report returns the text of a file's newest job report of this kind, or ""
// if Tdarr has none.
func (c *Client) Report(ctx context.Context, footprintID, job string) (string, error) {
	var names []string
	if err := c.post(ctx, "list-footprintId-reports", map[string]any{"footprintId": footprintID}, &names); err != nil {
		return "", err
	}
	// footprint()version()job()jobID()unixMillis.txt
	var name, jobID string
	var newest int64
	for _, n := range names {
		p := strings.Split(n, "()")
		if len(p) != 5 || p[2] != job {
			continue
		}
		at, err := strconv.ParseInt(strings.TrimSuffix(p[4], ".txt"), 10, 64)
		if err == nil && at > newest {
			name, jobID, newest = n, p[3], at
		}
	}
	if name == "" {
		return "", nil
	}
	var report struct {
		Text string `json:"text"`
	}
	err := c.post(ctx, "read-job-file", map[string]any{"footprintId": footprintID, "jobId": jobID, "jobFileId": name}, &report)
	return report.Text, err
}

// Held is a file whose flow is paused until someone reviews it.
type Held struct {
	Path, Name string
	OldMB      float64 // the file as it was
	NewMB      float64 // what the flow made of it
}

// reviewStatus is what Tdarr calls a staged file that waits for review.
const reviewStatus = "requireReview"

// staged reads Tdarr's staged files, each as Tdarr sent it: approving one hands
// the whole row back.
func (c *Client) staged(ctx context.Context) ([]json.RawMessage, error) {
	var rows []json.RawMessage
	err := c.post(ctx, "cruddb", map[string]any{"collection": "StagedJSONDB", "mode": "getAll"}, &rows)
	return rows, err
}

type stagedRow struct {
	ID       string `json:"_id"`
	Status   string `json:"status"`
	Original struct {
		Name   string  `json:"fileNameWithoutExtension"`
		SizeMB float64 `json:"file_size"`
	} `json:"originalLibraryFile"`
	Output struct {
		SizeMB float64 `json:"file_size"`
	} `json:"lastCompletedCacheFile"`
}

// Held lists the files waiting for review.
func (c *Client) Held(ctx context.Context) ([]Held, error) {
	rows, err := c.staged(ctx)
	if err != nil {
		return nil, err
	}
	var out []Held
	for _, raw := range rows {
		var r stagedRow
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		if r.Status == reviewStatus {
			out = append(out, Held{Path: r.ID, Name: r.Original.Name, OldMB: r.Original.SizeMB, NewMB: r.Output.SizeMB})
		}
	}
	return out, nil
}

// ErrNotHeld says a file isn't waiting for review any more.
var ErrNotHeld = errors.New("tdarr: the file isn't waiting for review")

// Review approves a held file, as the Reviewed button does: it sends Tdarr's
// own row for the file back with the verdict "reviewed".
func (c *Client) Review(ctx context.Context, path string) error {
	rows, err := c.staged(ctx)
	if err != nil {
		return err
	}
	for _, raw := range rows {
		var r stagedRow
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		if r.ID == path && r.Status == reviewStatus {
			return c.post(ctx, "transcode-user-verdict", map[string]any{"obj": raw, "verdict": "reviewed"}, nil)
		}
	}
	return ErrNotHeld
}

// StillHeld says whether a file is still waiting for review.
func (c *Client) StillHeld(ctx context.Context, path string) (bool, error) {
	held, err := c.Held(ctx)
	for _, h := range held {
		if h.Path == path {
			return true, err
		}
	}
	return false, err
}

// Requeue puts a failed file back in the queue of its job, so it runs again.
func (c *Client) Requeue(ctx context.Context, job, path string) error {
	field := "TranscodeDecisionMaker"
	if job == HealthCheck {
		field = "HealthCheck"
	}
	return c.post(ctx, "cruddb", map[string]any{
		"collection": "FileJSONDB", "mode": "update", "docID": path,
		"obj": map[string]any{field: "Queued"},
	}, nil)
}
