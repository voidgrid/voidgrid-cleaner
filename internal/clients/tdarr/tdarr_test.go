package tdarr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFailedAndReport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Data struct {
				Start     int    `json:"start"`
				JobFileID string `json:"jobFileId"`
				JobID     string `json:"jobId"`
				Opts      struct {
					Table string `json:"table"`
				} `json:"opts"`
			} `json:"data"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if r.Header.Get("x-api-key") != "" {
			t.Error("sent a key without one set")
		}
		switch r.URL.Path {
		case "/api/v2/client/status-tables":
			if body.Data.Opts.Table != "table6" {
				t.Errorf("table = %q", body.Data.Opts.Table)
			}
			rows := []string{`{"file":"/m/a.mkv"}`, `{"file":"/m/b.mkv"}`}
			_, _ = w.Write([]byte(`{"totalCount":2,"array":[` + rows[body.Data.Start] + `]}`))
		case "/api/v2/list-footprintId-reports":
			_, _ = w.Write([]byte(`["f()2()transcode()old()100.txt","f()2()transcode()new()200.txt","f()2()healthcheck()hc()300.txt"]`))
		case "/api/v2/read-job-file":
			if body.Data.JobID != "new" || body.Data.JobFileID != "f()2()transcode()new()200.txt" {
				t.Errorf("read %q %q", body.Data.JobID, body.Data.JobFileID)
			}
			_, _ = w.Write([]byte(`{"text":"the report"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL + "/", HTTP: srv.Client()}

	files, err := c.Failed(context.Background(), HealthCheck)
	if err != nil || len(files) != 2 || files[1].Path != "/m/b.mkv" {
		t.Fatalf("failed = %v, %v", files, err)
	}
	text, err := c.Report(context.Background(), "f", Transcode)
	if err != nil || text != "the report" {
		t.Fatalf("report = %q, %v", text, err)
	}
}
