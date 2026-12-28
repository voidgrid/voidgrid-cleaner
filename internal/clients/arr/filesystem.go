package arr

import (
	"context"
	"net/http"
	"net/url"
)

// ListFolder lists the files and folders in a folder as this app sees them. A
// folder that isn't there lists nothing. path must end with a slash.
func (c *Client) ListFolder(ctx context.Context, path string) (files, folders []string, err error) {
	q := url.Values{"path": {path}, "includeFiles": {"true"}, "allowFoldersWithoutTrailingSlashes": {"true"}}
	var out struct {
		Files       []struct{ Path string } `json:"files"`
		Directories []struct{ Path string } `json:"directories"`
	}
	if err := c.call(ctx, http.MethodGet, "/api/v3/filesystem?"+q.Encode(), nil, &out); err != nil {
		return nil, nil, err
	}
	for _, f := range out.Files {
		files = append(files, f.Path)
	}
	for _, d := range out.Directories {
		folders = append(folders, d.Path)
	}
	return files, folders, nil
}
