package prowlarr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestFailing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "k" {
			t.Errorf("key = %q", r.Header.Get("X-Api-Key"))
		}
		switch r.URL.Path {
		case "/api/v1/indexer":
			_, _ = w.Write([]byte(`[{"id":1,"name":"Alpha","enable":true},{"id":2,"name":"Beta","enable":true},{"id":3,"name":"Gamma","enable":false}]`))
		case "/api/v1/indexerstatus":
			// 2 has no times; 3 is disabled by the user; 9 is gone.
			_, _ = w.Write([]byte(`[
				{"indexerId":1,"disabledTill":"2026-12-02T14:05:00Z","initialFailure":"2026-12-02T12:10:00Z","mostRecentFailure":"2026-12-02T13:55:00Z"},
				{"indexerId":2,"initialFailure":null,"mostRecentFailure":null},
				{"indexerId":3,"disabledTill":"2026-12-02T14:05:00Z"},
				{"indexerId":9,"disabledTill":"2026-12-02T14:05:00Z"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL + "/", APIKey: "k", HTTP: srv.Client()}
	got, err := c.Failing(context.Background())
	if err != nil || len(got) != 2 {
		t.Fatalf("failing = %+v, %v", got, err)
	}
	if got[0].Name != "Alpha" || !got[0].DisabledTill.Equal(time.Date(2026, 12, 2, 14, 5, 0, 0, time.UTC)) ||
		got[0].InitialFailure.IsZero() || got[0].LastFailure.IsZero() {
		t.Fatalf("alpha = %+v", got[0])
	}
	if got[1].Name != "Beta" || !got[1].DisabledTill.IsZero() {
		t.Fatalf("beta = %+v", got[1])
	}
}

func TestFailingErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/indexer" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}
	if _, err := c.Failing(context.Background()); err == nil {
		t.Fatal("a refused status call counted as no failures")
	}
}
