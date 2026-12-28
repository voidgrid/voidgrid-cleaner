package arr

import (
	"context"
	"net/http"
)

// SeasonFolderFormat is how this app names season folders, e.g. "Season {season}".
func (s *Sonarr) SeasonFolderFormat(ctx context.Context) (string, error) {
	var out struct {
		SeasonFolderFormat string `json:"seasonFolderFormat"`
	}
	err := s.call(ctx, http.MethodGet, "/api/v3/config/naming", nil, &out)
	return out.SeasonFolderFormat, err
}

// DeleteMovieFile deletes a movie's file; the movie stays.
func (r *Radarr) DeleteMovieFile(ctx context.Context, movieFileID int64) error {
	return r.call(ctx, http.MethodDelete, "/api/v3/moviefile/"+id(movieFileID), nil, nil)
}
