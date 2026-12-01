// Package tdarr reads failed files and their job reports from a Tdarr server
// (API v2, checked against 3.10).
package tdarr

import (
	"context"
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
