package sabnzbd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHistoryAndForget(t *testing.T) {
	forgot := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case q.Get("apikey") != "k":
			_, _ = w.Write([]byte(`{"status":false,"error":"API Key Incorrect"}`))
		case q.Get("name") == "delete":
			forgot = q.Get("value")
			_, _ = w.Write([]byte(`{"status":true}`))
		default:
			_, _ = w.Write([]byte(`{"history":{"slots":[{"nzo_id":"n` + q.Get("archive") + `","status":"Completed"}]}}`)) //nolint:gosec // a test server
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	c := &Client{BaseURL: srv.URL, APIKey: "k", HTTP: srv.Client()}
	got, err := c.History(ctx)
	if err != nil || len(got) != 2 || got[0].ID != "n0" || got[1].ID != "n1" {
		t.Fatal(got, err)
	}
	if err := c.Forget(ctx, "n1"); err != nil || forgot != "n1" {
		t.Fatal(forgot, err)
	}
	if c.Forget(ctx, "all") == nil {
		t.Fatal("forgot everything")
	}
	if _, err := (&Client{BaseURL: srv.URL, HTTP: srv.Client()}).History(ctx); err == nil {
		t.Fatal("a wrong key read as no history")
	}
}
