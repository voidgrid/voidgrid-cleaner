// Package qbittorrent lists and removes torrents (Web API v2; fields checked
// against qBittorrent's source).
package qbittorrent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Client calls one qBittorrent Web UI, signing in when it has to.
type Client struct {
	BaseURL            string
	Username, Password string
	HTTP               *http.Client

	mu     sync.Mutex
	authed *http.Client // HTTP with this client's session cookie
}

// Torrent is one torrent. The Max fields are the limits in force, whether its
// own or the global ones; -1 means none.
type Torrent struct {
	Hash         string  `json:"hash"`
	Name         string  `json:"name"`
	Category     string  `json:"category"`
	ContentPath  string  `json:"content_path"`
	Size         int64   `json:"size"`
	Progress     float64 `json:"progress"`
	Ratio        float64 `json:"ratio"`        // -1 when too high to count
	SeedingTime  int64   `json:"seeding_time"` // seconds
	LastActivity int64   `json:"last_activity"`
	MaxRatio     float64 `json:"max_ratio"`
	MaxSeeding   int64   `json:"max_seeding_time"`          // minutes
	MaxInactive  int64   `json:"max_inactive_seeding_time"` // minutes
	LimitsMode   string  `json:"share_limits_mode"`         // "MatchAll", else any one is enough
}

// Unlimited is a torrent with no share limit at all.
func (t Torrent) Unlimited() bool { return t.MaxRatio < 0 && t.MaxSeeding < 0 && t.MaxInactive < 0 }

// LimitReached is qBittorrent's own share limit test. One with no limit never
// reaches it.
func (t Torrent) LimitReached(now time.Time) bool {
	if t.Progress < 1 || t.Unlimited() {
		return false
	}
	var met []bool
	if t.MaxRatio >= 0 {
		met = append(met, t.Ratio < 0 || t.Ratio >= t.MaxRatio)
	}
	if t.MaxSeeding >= 0 {
		met = append(met, t.SeedingTime/60 >= t.MaxSeeding)
	}
	if t.MaxInactive >= 0 {
		met = append(met, (now.Unix()-t.LastActivity)/60 >= t.MaxInactive)
	}
	all := t.LimitsMode == "MatchAll"
	for _, m := range met {
		if m != all {
			return m
		}
	}
	return all
}

// Torrents lists every torrent.
func (c *Client) Torrents(ctx context.Context) ([]Torrent, error) {
	b, err := c.call(ctx, http.MethodGet, "/api/v2/torrents/info", nil)
	if err != nil {
		return nil, err
	}
	var out []Torrent
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("qbittorrent: torrents: %w", err)
	}
	return out, nil
}

// Delete removes one torrent, with its files if asked.
func (c *Client) Delete(ctx context.Context, hash string, files bool) error {
	// "all" would take every torrent.
	if hash == "" || hash == "all" || strings.Contains(hash, "|") {
		return errors.New("qbittorrent: delete needs one torrent's hash")
	}
	_, err := c.call(ctx, http.MethodPost, "/api/v2/torrents/delete",
		url.Values{"hashes": {hash}, "deleteFiles": {fmt.Sprint(files)}})
	return err
}

// call sends one request, signing in first or again if the session is gone.
func (c *Client) call(ctx context.Context, method, path string, form url.Values) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for try := 0; ; try++ {
		if c.authed == nil {
			if err := c.login(ctx); err != nil {
				return nil, err
			}
		}
		code, body, err := c.send(ctx, c.authed, method, path, form)
		switch {
		case err != nil:
			return nil, err
		case (code == http.StatusForbidden || code == http.StatusUnauthorized) && try == 0:
			c.authed = nil
		case code/100 != 2:
			return nil, fmt.Errorf("qbittorrent: %s %s: HTTP %d", method, path, code)
		default:
			return body, nil
		}
	}
}

func (c *Client) login(ctx context.Context) error {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return fmt.Errorf("qbittorrent: %w", err)
	}
	hc := http.Client{}
	if c.HTTP != nil {
		hc = *c.HTTP
	}
	hc.Jar = jar
	code, body, err := c.send(ctx, &hc, http.MethodPost, "/api/v2/auth/login",
		url.Values{"username": {c.Username}, "password": {c.Password}})
	if err != nil {
		return err
	}
	// Older versions answer 200 "Fails." to a wrong password.
	if code/100 != 2 || strings.TrimSpace(string(body)) == "Fails." {
		return fmt.Errorf("qbittorrent: sign-in refused (HTTP %d)", code)
	}
	c.authed = &hc
	return nil
}

func (c *Client) send(ctx context.Context, hc *http.Client, method, path string, form url.Values) (int, []byte, error) {
	base := strings.TrimRight(c.BaseURL, "/")
	req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, fmt.Errorf("qbittorrent: %w", err)
	}
	req.Header.Set("Referer", base) // qBittorrent's CSRF check
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ue := (*url.Error)(nil); errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, nil, fmt.Errorf("qbittorrent: %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return 0, nil, fmt.Errorf("qbittorrent: %s %s: %w", method, path, err)
	}
	return resp.StatusCode, b, nil
}
