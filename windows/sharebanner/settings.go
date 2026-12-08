//go:build windows

package sharebanner

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// The banner remembers on the Work PC whether the person there minimized it
// and where they last dragged it, so later sessions open the same way and in
// the same place. The screen helper normally runs as LocalSystem and keeps
// these in ProgramData next to its log; when it cannot write there, they are
// simply not remembered.

type bannerSettings struct {
	Minimized bool `json:"minimized"`
	// Moved says X and Y hold where the person dragged the banner: the top
	// centre of the banner in screen pixels.
	Moved bool  `json:"moved,omitempty"`
	X     int32 `json:"x,omitempty"`
	Y     int32 `json:"y,omitempty"`
}

// settingsPath returns where the settings are kept; tests replace it.
var settingsPath = func() string {
	base := os.Getenv("ProgramData")
	if base == "" {
		base = `C:\ProgramData`
	}
	return filepath.Join(base, "DeskFerry", "share-banner.json")
}

func loadSettings() bannerSettings {
	var settings bannerSettings
	if data, err := os.ReadFile(settingsPath()); err == nil {
		if json.Unmarshal(data, &settings) != nil {
			settings = bannerSettings{}
		}
	}
	return settings
}

// updateSettings changes the saved settings and keeps the others.
func updateSettings(change func(*bannerSettings)) {
	settings := loadSettings()
	change(&settings)
	path := settingsPath()
	data, err := json.Marshal(settings)
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil {
		return
	}
	temp := path + ".tmp"
	if os.WriteFile(temp, data, 0o644) != nil {
		return
	}
	if os.Rename(temp, path) != nil {
		_ = os.Remove(temp)
	}
}

func loadMinimized() bool { return loadSettings().Minimized }

func saveMinimized(minimized bool) {
	updateSettings(func(s *bannerSettings) { s.Minimized = minimized })
}

// loadPosition returns where the person last dragged the banner (its top
// centre), if they did.
func loadPosition() (x, y int32, ok bool) {
	settings := loadSettings()
	return settings.X, settings.Y, settings.Moved
}

func savePosition(x, y int32) {
	updateSettings(func(s *bannerSettings) { s.Moved, s.X, s.Y = true, x, y })
}
