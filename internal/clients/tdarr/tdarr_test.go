package tdarr

import (
	"context"
	"encoding/json"
	"errors"
	"io"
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

func TestHeldReviewRequeue(t *testing.T) {
	const held = `{"_id":"/m/a.mkv","status":"requireReview","extra":1,"originalLibraryFile":{"fileNameWithoutExtension":"a","file_size":7900},` +
		`"lastCompletedCacheFile":{"file_size":430}}`
	const busy = `{"_id":"/m/b.mkv","status":"processing"}`
	var verdict, update map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Error(err)
		}
		switch {
		case r.URL.Path == "/api/v2/cruddb" && body.Data["collection"] == "StagedJSONDB" && body.Data["mode"] == "getAll":
			_, _ = w.Write([]byte("[" + held + "," + busy + "]"))
		case r.URL.Path == "/api/v2/cruddb" && body.Data["collection"] == "FileJSONDB":
			update = body.Data
		case r.URL.Path == "/api/v2/transcode-user-verdict":
			verdict = body.Data
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: srv.Client()}
	ctx := context.Background()

	got, err := c.Held(ctx)
	if err != nil || len(got) != 1 || got[0] != (Held{Path: "/m/a.mkv", Name: "a", OldMB: 7900, NewMB: 430}) {
		t.Fatalf("held = %+v, %v", got, err)
	}
	if still, err := c.StillHeld(ctx, "/m/a.mkv"); err != nil || !still {
		t.Fatalf("still held = %v, %v", still, err)
	}
	if still, _ := c.StillHeld(ctx, "/m/b.mkv"); still {
		t.Fatal("a file that's processing counted as held")
	}

	// Approving hands Tdarr's own row back, unchanged.
	if err := c.Review(ctx, "/m/a.mkv"); err != nil {
		t.Fatal(err)
	}
	row, _ := json.Marshal(verdict["obj"])
	var want, have map[string]any
	_ = json.Unmarshal([]byte(held), &want)
	_ = json.Unmarshal(row, &have)
	if verdict["verdict"] != "reviewed" || have["extra"] != want["extra"] || have["_id"] != "/m/a.mkv" {
		t.Fatalf("verdict = %v", verdict)
	}
	verdict = nil
	if err := c.Review(ctx, "/m/b.mkv"); !errors.Is(err, ErrNotHeld) || verdict != nil {
		t.Fatalf("approving a file that isn't held: %v, %v", err, verdict)
	}

	if err := c.Requeue(ctx, Transcode, "/m/a.mkv"); err != nil {
		t.Fatal(err)
	}
	if obj := update["obj"].(map[string]any); update["mode"] != "update" || update["docID"] != "/m/a.mkv" || obj["TranscodeDecisionMaker"] != "Queued" {
		t.Fatalf("requeue = %v", update)
	}
	if err := c.Requeue(ctx, HealthCheck, "/m/a.mkv"); err != nil {
		t.Fatal(err)
	}
	if obj := update["obj"].(map[string]any); obj["HealthCheck"] != "Queued" {
		t.Fatalf("health requeue = %v", update)
	}
}
