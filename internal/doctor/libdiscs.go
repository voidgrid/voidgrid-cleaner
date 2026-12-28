package doctor

import (
	"context"
	"encoding/json"
	"path"
	"strings"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/arr"
	"github.com/voidgrid/voidgrid-cleaner/internal/converter"
	"github.com/voidgrid/voidgrid-cleaner/internal/storage"
)

// KindDisc is a disc image or unpacked disc sitting in a library.
const KindDisc = "disc_in_library"

// DiscLister lists the discs the converter can see.
type DiscLister interface {
	Discs(context.Context) ([]converter.Disc, error)
}

func under(p, folder string) bool {
	folder = strings.TrimSuffix(folder, "/")
	return folder != "" && strings.HasPrefix(p, folder+"/")
}

// libraryDiscs reports the discs under Radarr's and Sonarr's root folders, so
// they can be converted from here.
func (d *Doctor) libraryDiscs(ctx context.Context, s *snapshot) ([]storage.Finding, error) {
	if d.Discs == nil {
		return nil, nil
	}
	discs, err := d.Discs.Discs(ctx)
	if err != nil {
		return nil, err
	}
	inRoot := func(p string, roots []arr.RootFolder) bool {
		for _, r := range roots {
			if under(p, r.Path) {
				return true
			}
		}
		return false
	}
	var out []storage.Finding
	for _, disc := range discs {
		movie := inRoot(disc.Path, s.radarr.roots)
		if !movie && !inRoot(disc.Path, s.sonarr.roots) {
			continue // a download; a stuck one has its own finding
		}
		link := DiscLink{Path: disc.Path, Movie: movie}
		title := path.Base(disc.Path)
		for _, m := range s.movies {
			if disc.Path == m.Path || under(disc.Path, m.Path) {
				link.MovieID, title = m.ID, m.Title+": "+title
			}
		}
		for _, sr := range s.series {
			if under(disc.Path, sr.Path) {
				link.SeriesID, title = sr.ID, sr.Title+": "+title
			}
		}
		data, err := json.Marshal(link)
		if err != nil {
			return nil, err
		}
		out = append(out, storage.Finding{Kind: KindDisc, Subject: disc.Path, Title: title, Detail: disc.Path, Severity: "check", Data: string(data)})
	}
	return out, nil
}

// previewDisc offers the convert link; there's nothing to apply.
func previewDisc(p *Preview) error {
	var link DiscLink
	if err := json.Unmarshal([]byte(p.Finding.Data), &link); err != nil {
		return err
	}
	p.Discs = []DiscLink{link}
	p.Lines = []string{"A disc in the library. Convert it to make files of the titles you pick."}
	return nil
}
