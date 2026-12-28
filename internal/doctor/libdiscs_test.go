package doctor

import (
	"context"
	"testing"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/arr"
	"github.com/voidgrid/voidgrid-cleaner/internal/converter"
)

type fakeLister []converter.Disc

func (f fakeLister) Discs(context.Context) ([]converter.Disc, error) { return f, nil }

// Library discs are findings with a convert link; downloads aren't.
func TestLibraryDiscs(t *testing.T) {
	d := &Doctor{Discs: fakeLister{{Path: "/tv/Show/d1.iso"}, {Path: "/movies/Loose/d.iso"}, {Path: "/dl/x.iso"}}}
	s := &snapshot{
		radarr: arrState{roots: []arr.RootFolder{{Path: "/movies"}}},
		sonarr: arrState{roots: []arr.RootFolder{{Path: "/tv/"}}},
		series: []arr.Series{{ID: 5, Title: "Show", Path: "/tv/Show"}},
	}
	fs, err := d.libraryDiscs(context.Background(), s)
	if err != nil || len(fs) != 2 || fs[0].Title != "Show: d1.iso" {
		t.Fatalf("%+v %v", fs, err)
	}
	for i, want := range []DiscLink{{Path: "/tv/Show/d1.iso", SeriesID: 5}, {Path: "/movies/Loose/d.iso", Movie: true}} {
		p := Preview{Finding: fs[i]}
		if err := previewDisc(&p); err != nil || p.CanFix || len(p.Discs) != 1 || p.Discs[0] != want {
			t.Errorf("%+v %v", p, err)
		}
	}
}
