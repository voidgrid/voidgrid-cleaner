package doctor

import (
	"context"
	"errors"
	"testing"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/arr"
)

func TestDownloadingIsNotMissing(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.radarr.movies = append(w.radarr.movies, arr.Movie{ID: 2, Title: "Lost", TmdbID: 2, IsAvailable: true, Monitored: true})
	w.sonarr.series = []arr.Series{{ID: 3, Title: "Show", TvdbID: 30}, {ID: 4, Title: "Empty", TvdbID: 40}}
	w.sonarr.series[0].Statistics.EpisodeFileCount = 1
	w.sonarr.episodes = []arr.MissingEpisode{
		{ID: 71, SeriesID: 3, SeasonNumber: 1, EpisodeNumber: 1},
		{ID: 72, SeriesID: 3, SeasonNumber: 1, EpisodeNumber: 2},
		{ID: 81, SeriesID: 4, SeasonNumber: 1, EpisodeNumber: 1},
	}
	subjects := func() map[string]string {
		w.d.Run(ctx)
		out := map[string]string{}
		for _, f := range w.open(t, KindMissing) {
			out[f.Subject] = f.Title
		}
		return out
	}
	if got := subjects(); len(got) != 3 || got["episodes:3"] != ": 2 missing" {
		t.Fatalf("nothing queued: %v", got)
	}

	w.radarr.queue = []arr.QueueRecord{{MovieID: 2}}
	w.sonarr.queue = []arr.QueueRecord{{SeriesID: 3, EpisodeID: 71}, {SeriesID: 4, EpisodeID: 99}}
	if got := subjects(); len(got) != 1 || got["episodes:3"] != ": 1 missing" {
		t.Fatalf("queued: %v", got)
	}

	// With a queue unread, nothing about missing changes.
	w.sonarr.queue, w.sonarr.queueErr = nil, errors.New("down")
	if got := subjects(); len(got) != 1 {
		t.Fatalf("queue unread: %v", got)
	}
}
