package converter

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/httpjson"
)

// ErrNoJob means the converter doesn't know the job: it has restarted since.
var ErrNoJob = errors.New("converter: no such job")

// Client calls a converter.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

// Discs lists the disc images the converter can see.
func (c *Client) Discs(ctx context.Context) ([]Disc, error) {
	var out []Disc
	err := c.call(ctx, http.MethodGet, "/discs", nil, &out)
	return out, err
}

// Scan reads a disc's titles; the answer says to ask again while it's reading.
func (c *Client) Scan(ctx context.Context, path string) (Scan, error) {
	var out Scan
	err := c.call(ctx, http.MethodGet, "/scan?"+url.Values{"path": {path}}.Encode(), nil, &out)
	return out, err
}

// Add queues a job.
func (c *Client) Add(ctx context.Context, j Job) error {
	return c.call(ctx, http.MethodPost, "/jobs", j, nil)
}

// Job says how a job is going.
func (c *Client) Job(ctx context.Context, id string) (Status, error) {
	var out Status
	err := c.call(ctx, http.MethodGet, "/jobs/"+url.PathEscape(id), nil, &out)
	var se *httpjson.StatusError
	if errors.As(err, &se) && se.Code == http.StatusNotFound {
		return out, ErrNoJob
	}
	return out, err
}

func (c *Client) call(ctx context.Context, method, path string, body, out any) error {
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+c.Token)
	return httpjson.Do(ctx, c.HTTP, "converter", method, strings.TrimRight(c.BaseURL, "/")+path, hdr, body, out)
}
