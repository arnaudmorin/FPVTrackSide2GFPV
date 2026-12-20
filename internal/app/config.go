// Package app is the local control panel: settings, start/stop, status and a
// view of what is published, served as a web page on the bridge laptop.
package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Config is what the operator sets on the page. It is saved in config.json in
// the data directory; the push token is kept there in clear (file mode 0600).
type Config struct {
	FPVTURL         string `json:"fpvt_url"`
	Server          string `json:"server"`
	Event           string `json:"event"`
	Token           string `json:"token,omitempty"`
	IntervalSeconds int    `json:"interval_seconds"`
	PublishNames    bool   `json:"publish_names"`
	// ConsecutiveLaps is the N of "best N consecutive laps"; 0 = FPVTrackside's PB laps.
	ConsecutiveLaps int `json:"consecutive_laps"`
	// Enabled: publishing was on when the bridge last ran, so it resumes on start.
	Enabled bool `json:"enabled"`
}

func DefaultConfig() Config {
	return Config{
		FPVTURL:         "http://localhost:8080",
		Server:          "https://link.gfpv.fr",
		IntervalSeconds: 3,
	}
}

// Missing lists what must still be filled in before publishing.
func (c Config) Missing() []string {
	var m []string
	if c.FPVTURL == "" {
		m = append(m, "fpvt_url")
	}
	if c.Server == "" {
		m = append(m, "server")
	}
	if c.Event == "" {
		m = append(m, "event")
	}
	if c.Token == "" {
		m = append(m, "token")
	}
	return m
}

// Normalize trims the fields and checks them.
func (c *Config) Normalize() error {
	c.FPVTURL = normURL(c.FPVTURL, "http", "8080")
	c.Server = normURL(c.Server, "https", "")
	if c.Server == "" {
		c.Server = DefaultConfig().Server
	}
	c.Event = strings.TrimSpace(c.Event)
	c.Token = strings.TrimSpace(c.Token)
	if c.IntervalSeconds == 0 {
		c.IntervalSeconds = 3
	}
	if c.IntervalSeconds < 1 || c.IntervalSeconds > 60 {
		return errors.New("the polling interval must be between 1 and 60 seconds")
	}
	if c.ConsecutiveLaps < 0 || c.ConsecutiveLaps > 20 {
		return errors.New("consecutive laps must be between 1 and 20, or empty to follow FPVTrackside")
	}
	for name, u := range map[string]string{"FPVTrackside address": c.FPVTURL, "GFPV Link server": c.Server} {
		if u == "" {
			continue
		}
		p, err := url.Parse(u)
		if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
			return fmt.Errorf("%s: %q is not a web address", name, u)
		}
	}
	if c.Event != "" && !regexp.MustCompile(`^[A-Za-z0-9_-]+$`).MatchString(c.Event) {
		return fmt.Errorf("event ID: %q is not a GFPV event ID (letters, digits and dashes)", c.Event)
	}
	return nil
}

// normURL accepts "192.168.1.20" or "host:8080" and makes it a URL without a
// trailing slash, adding the scheme (and port) when they are left out.
func normURL(s, scheme, defPort string) string {
	s = strings.TrimRight(strings.TrimSpace(s), "/")
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = scheme + "://" + s
		if defPort != "" {
			if p, err := url.Parse(s); err == nil && p.Port() == "" && p.Path == "" {
				s += ":" + defPort
			}
		}
	}
	return s
}

func loadConfig(path string) (Config, error) {
	c := DefaultConfig()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return DefaultConfig(), fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func saveConfig(path string, c Config) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// stateFile is where a race day's ids are kept.
func stateFile(dir, event string) string {
	return filepath.Join(dir, "ids-"+regexp.MustCompile(`[^A-Za-z0-9_-]+`).ReplaceAllString(event, "_")+".json")
}
