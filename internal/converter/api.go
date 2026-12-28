// Package converter turns titles on disc images into separate MKV files. It is
// both the service that runs HandBrake, in its own container, and the client
// cleaner talks to it with.
package converter

// Disc is a disc image the converter can read.
type Disc struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// Title is one title on a disc.
type Title struct {
	Index    int      `json:"index"`
	Seconds  int      `json:"seconds"`
	Chapters int      `json:"chapters"`
	Height   int      `json:"height"`
	Audio    []string `json:"audio"` // language codes
	Subs     []string `json:"subs"`
}

// Scan is what's known about a disc; Titles is empty while Scanning.
type Scan struct {
	Scanning bool    `json:"scanning"`
	Error    string  `json:"error,omitempty"`
	Titles   []Title `json:"titles,omitempty"`
}

// Settings is how a title is encoded.
type Settings struct {
	Quality   int    `json:"quality"` // constant quality; lower is better
	TenBit    bool   `json:"tenBit"`
	MaxHeight int    `json:"maxHeight"`
	Audio     string `json:"audio"` // language codes, comma-separated, or "any"
	Subs      string `json:"subs"`
}

// The defaults are Tdarr's settings for high-bitrate sources, which discs are.
var (
	Defaults      = Settings{Quality: 24, TenBit: true, MaxHeight: 1080, Audio: "eng,spa,jpn,und", Subs: "eng,spa,jpn"}
	MovieDefaults = Settings{Quality: 23, MaxHeight: 1080, Audio: "eng,spa,jpn,und", Subs: "eng,spa,jpn"}
)

// Job asks for one title of a disc as a file called Name.
type Job struct {
	ID      string `json:"id"`
	Path    string `json:"path"`
	Title   int    `json:"title"`
	Seconds int    `json:"seconds"` // the title's length, which the file must match
	Dir     string `json:"dir"`     // the movie or season folder the file goes in
	Name    string `json:"name"`
	Settings
}

// Job states.
const (
	Queued  = "queued"
	Running = "running"
	Done    = "done"
	Failed  = "failed"
)

// Status is how a job is going. Output is set once it's Done.
type Status struct {
	State   string `json:"state"`
	Percent int    `json:"percent"`
	Output  string `json:"output,omitempty"`
	Error   string `json:"error,omitempty"`
}
