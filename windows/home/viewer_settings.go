//go:build windows

package homewindows

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"deskferry/internal/screenview"
)

// viewerSettings are Screen Viewer choices remembered per destination.
type viewerSettings struct {
	MinFPS map[string]int `json:"min_fps,omitempty"`
	// AutoCopyOff stops copies on the Work PC from landing on this PC's
	// clipboard while in control; auto-copy is on by default.
	AutoCopyOff bool `json:"auto_copy_off,omitempty"`
	// SoundQuality is the chosen sound quality per destination; missing
	// means Adaptive.
	SoundQuality map[string]string `json:"sound_quality,omitempty"`
	// Display is the shared Work PC monitor per destination; missing means
	// every monitor.
	Display map[string]string `json:"display,omitempty"`
	// MonitorMap is, per destination, what each of this PC's monitors shows
	// in full screen.
	MonitorMap map[string][]fullscreenAssignment `json:"monitor_map,omitempty"`
}

func loadViewerMonitorMap(destination string) []fullscreenAssignment {
	return loadViewerSettings().MonitorMap[strings.ToLower(destination)]
}

func saveViewerMonitorMap(destination string, assignments []fullscreenAssignment) error {
	path, err := viewerSettingsPath()
	if err != nil {
		return err
	}
	settings := loadViewerSettings()
	if settings.MonitorMap == nil {
		settings.MonitorMap = map[string][]fullscreenAssignment{}
	}
	settings.MonitorMap[strings.ToLower(destination)] = assignments
	return writeViewerSettings(path, settings)
}

// loadViewerDisplay returns the destination's display choice.
func loadViewerDisplay(destination string) string {
	if value, ok := loadViewerSettings().Display[strings.ToLower(destination)]; ok && value != "" {
		return value
	}
	return screenview.DisplayAll
}

func saveViewerDisplay(destination, id string) error {
	path, err := viewerSettingsPath()
	if err != nil {
		return err
	}
	settings := loadViewerSettings()
	if settings.Display == nil {
		settings.Display = map[string]string{}
	}
	if id == screenview.DisplayAll {
		delete(settings.Display, strings.ToLower(destination))
	} else {
		settings.Display[strings.ToLower(destination)] = id
	}
	return writeViewerSettings(path, settings)
}

// loadViewerSoundQuality returns the destination's sound quality choice.
func loadViewerSoundQuality(destination string) string {
	if value, ok := loadViewerSettings().SoundQuality[strings.ToLower(destination)]; ok {
		return value
	}
	return soundQualityAdaptive
}

func saveViewerSoundQuality(destination, value string) error {
	path, err := viewerSettingsPath()
	if err != nil {
		return err
	}
	settings := loadViewerSettings()
	if settings.SoundQuality == nil {
		settings.SoundQuality = map[string]string{}
	}
	if value == soundQualityAdaptive {
		delete(settings.SoundQuality, strings.ToLower(destination))
	} else {
		settings.SoundQuality[strings.ToLower(destination)] = value
	}
	return writeViewerSettings(path, settings)
}

func viewerSettingsPath() (string, error) {
	path, err := settingsPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "screen-viewer.json"), nil
}

func loadViewerSettings() viewerSettings {
	var settings viewerSettings
	path, err := viewerSettingsPath()
	if err != nil {
		return settings
	}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &settings)
	}
	return settings
}

// loadViewerMinFPS returns the destination's Min fps, or the default.
func loadViewerMinFPS(destination string) int {
	settings := loadViewerSettings()
	if value, ok := settings.MinFPS[strings.ToLower(destination)]; ok && value >= 0 && value <= screenview.MaxMinFPS {
		return value
	}
	return screenview.DefaultMinFPS
}

func saveViewerMinFPS(destination string, value int) error {
	if strings.TrimSpace(destination) == "" {
		return errors.New("no destination is selected")
	}
	path, err := viewerSettingsPath()
	if err != nil {
		return err
	}
	settings := loadViewerSettings()
	if settings.MinFPS == nil {
		settings.MinFPS = map[string]int{}
	}
	settings.MinFPS[strings.ToLower(destination)] = value
	return writeViewerSettings(path, settings)
}

// saveViewerAutoCopy remembers whether auto-copy is on, for every destination.
func saveViewerAutoCopy(on bool) error {
	path, err := viewerSettingsPath()
	if err != nil {
		return err
	}
	settings := loadViewerSettings()
	settings.AutoCopyOff = !on
	return writeViewerSettings(path, settings)
}

func writeViewerSettings(path string, settings viewerSettings) error {
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, append(data, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}
