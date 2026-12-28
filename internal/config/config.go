// Package config reads runtime configuration from environment variables.
// Every service URL and key comes from here (keys typically injected by a
// secrets manager); none are stored in the database.
package config

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"strconv"
	"strings"
)

// Config is the runtime configuration.
type Config struct {
	ListenAddr     string
	DBPath         string
	SeerrURL       string
	SeerrAPIKey    string
	PlexURL        string
	PlexToken      string
	RadarrURL      string
	RadarrAPIKey   string
	SonarrURL      string
	SonarrAPIKey   string
	TautulliURL    string
	TautulliAPIKey string
	// Discord is optional only while deletion is a dry run.
	DiscordBotToken  string
	DiscordPublicKey ed25519.PublicKey
	DiscordChannel   string
	// SeerrDBPath is Seerr's own SQLite file, mounted here to record requests for
	// items nobody requested; optional, assign is off without it.
	SeerrDBPath string
	// TdarrURL turns on the doctor's Tdarr sections; optional. The key is only
	// for a Tdarr with authentication on.
	TdarrURL    string
	TdarrAPIKey string
	// ConverterURL and ConverterToken turn on disc images; optional, but together.
	ConverterURL   string
	ConverterToken string
	// ProwlarrURL and ProwlarrAPIKey turn on the doctor's indexer check; optional, but together.
	ProwlarrURL    string
	ProwlarrAPIKey string
	// The download cleanup's clients; each set is optional, but together.
	QbitURL, QbitUsername, QbitPassword string
	SabURL, SabAPIKey                   string
	// SabDir is SABnzbd's completed folder as mounted here; SabRemoteDir is
	// SABnzbd's name for it.
	SabDir, SabRemoteDir string
	// DiscordAdminChannel takes tech alerts; optional.
	DiscordAdminChannel string
	DeleteLive          bool
}

// Load reads VGC_* variables, applying defaults. Every service setting is
// required.
func Load() (Config, error) {
	c := Config{
		ListenAddr: getEnv("VGC_LISTEN_ADDR", ":8790"),
		DBPath:     getEnv("VGC_DB_PATH", "/data/voidgrid-cleaner.db"),
	}
	var missing []string
	for _, v := range []struct {
		name string
		dst  *string
	}{
		{"VGC_SEERR_URL", &c.SeerrURL},
		{"VGC_SEERR_API_KEY", &c.SeerrAPIKey},
		{"VGC_PLEX_URL", &c.PlexURL},
		{"VGC_PLEX_TOKEN", &c.PlexToken},
		{"VGC_RADARR_URL", &c.RadarrURL},
		{"VGC_RADARR_API_KEY", &c.RadarrAPIKey},
		{"VGC_SONARR_URL", &c.SonarrURL},
		{"VGC_SONARR_API_KEY", &c.SonarrAPIKey},
		{"VGC_TAUTULLI_URL", &c.TautulliURL},
		{"VGC_TAUTULLI_API_KEY", &c.TautulliAPIKey},
	} {
		if *v.dst = os.Getenv(v.name); *v.dst == "" {
			missing = append(missing, v.name)
		}
	}
	if len(missing) > 0 {
		return c, fmt.Errorf("config: required but not set: %s", strings.Join(missing, ", "))
	}
	c.SeerrDBPath = os.Getenv("VGC_SEERR_DB")
	c.TdarrURL, c.TdarrAPIKey = os.Getenv("VGC_TDARR_URL"), os.Getenv("VGC_TDARR_API_KEY")
	c.ProwlarrURL, c.ProwlarrAPIKey = os.Getenv("VGC_PROWLARR_URL"), os.Getenv("VGC_PROWLARR_API_KEY")
	if c.ProwlarrURL == "" != (c.ProwlarrAPIKey == "") {
		return c, errors.New("config: VGC_PROWLARR_URL and VGC_PROWLARR_API_KEY go together")
	}
	c.ConverterURL, c.ConverterToken = os.Getenv("VGC_CONVERTER_URL"), os.Getenv("VGC_CONVERTER_TOKEN")
	if c.ConverterURL == "" != (c.ConverterToken == "") {
		return c, errors.New("config: VGC_CONVERTER_URL and VGC_CONVERTER_TOKEN go together")
	}
	c.QbitURL, c.QbitUsername, c.QbitPassword = os.Getenv("VGC_QBITTORRENT_URL"), os.Getenv("VGC_QBITTORRENT_USERNAME"), os.Getenv("VGC_QBITTORRENT_PASSWORD")
	if (c.QbitURL == "") != (c.QbitUsername == "") || (c.QbitURL == "") != (c.QbitPassword == "") {
		return c, errors.New("config: VGC_QBITTORRENT_URL, VGC_QBITTORRENT_USERNAME and VGC_QBITTORRENT_PASSWORD go together")
	}
	c.SabURL, c.SabAPIKey, c.SabDir = os.Getenv("VGC_SABNZBD_URL"), os.Getenv("VGC_SABNZBD_API_KEY"), os.Getenv("VGC_SABNZBD_COMPLETE_DIR")
	if (c.SabURL == "") != (c.SabAPIKey == "") || (c.SabURL == "") != (c.SabDir == "") {
		return c, errors.New("config: VGC_SABNZBD_URL, VGC_SABNZBD_API_KEY and VGC_SABNZBD_COMPLETE_DIR go together")
	}
	if c.SabRemoteDir = os.Getenv("VGC_SABNZBD_REMOTE_DIR"); c.SabRemoteDir == "" {
		c.SabRemoteDir = c.SabDir
	}
	for _, p := range []string{c.SabDir, c.SabRemoteDir} {
		if p != "" && (!path.IsAbs(p) || path.Clean(p) == "/") {
			return c, errors.New("config: VGC_SABNZBD_COMPLETE_DIR and VGC_SABNZBD_REMOTE_DIR must be full paths to a folder")
		}
	}
	c.DiscordBotToken, c.DiscordChannel = os.Getenv("VGC_DISCORD_BOT_TOKEN"), os.Getenv("VGC_DISCORD_CHANNEL")
	key := os.Getenv("VGC_DISCORD_PUBLIC_KEY")
	if c.DiscordBotToken == "" != (key == "") || key == "" != (c.DiscordChannel == "") {
		return c, errors.New("config: VGC_DISCORD_BOT_TOKEN, VGC_DISCORD_PUBLIC_KEY and VGC_DISCORD_CHANNEL go together")
	}
	if key != "" {
		b, err := hex.DecodeString(key)
		if err != nil || len(b) != ed25519.PublicKeySize {
			return c, errors.New("config: VGC_DISCORD_PUBLIC_KEY must be the application's hex public key")
		}
		c.DiscordPublicKey = b
		if _, err := strconv.ParseUint(c.DiscordChannel, 10, 64); err != nil {
			return c, errors.New("config: VGC_DISCORD_CHANNEL must be a Discord channel ID")
		}
	}
	if c.DiscordAdminChannel = os.Getenv("VGC_DISCORD_ADMIN_CHANNEL"); c.DiscordAdminChannel != "" {
		if c.DiscordBotToken == "" {
			return c, errors.New("config: VGC_DISCORD_ADMIN_CHANNEL needs the other VGC_DISCORD_ settings")
		}
		if _, err := strconv.ParseUint(c.DiscordAdminChannel, 10, 64); err != nil {
			return c, errors.New("config: VGC_DISCORD_ADMIN_CHANNEL must be a Discord channel ID")
		}
	}
	c.DeleteLive = os.Getenv("VGC_DELETE_LIVE") == "true"
	if c.DeleteLive && c.DiscordBotToken == "" {
		return c, errors.New("config: VGC_DELETE_LIVE needs the VGC_DISCORD_ settings")
	}
	return c, nil
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
