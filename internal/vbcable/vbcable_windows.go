//go:build windows

// Package vbcable installs VB-CABLE, VB-Audio's virtual audio cable, which
// gives a Work PC the microphone a remote viewer speaks into: DeskFerry plays
// the viewer's microphone into "CABLE Input", and apps hear it from the
// "CABLE Output" microphone.
//
// VB-CABLE is donationware by Vincent Burel (www.vb-cable.com); companies
// buy a licence per PC. DeskFerry downloads the official package from
// VB-Audio at install time and checks it against a pinned SHA-256, so it is
// never modified or shipped in DeskFerry's own files.
package vbcable

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"deskferry/internal/winaudio"
)

const (
	// PackageURL is the official VB-CABLE driver pack.
	PackageURL = "https://download.vb-audio.com/Download_CABLE/VBCABLE_Driver_Pack46.zip"
	// PackageSHA256 pins the pack DeskFerry was tested with; a different
	// download is refused.
	PackageSHA256 = "bc44e8974191a5a2427d6c979e2dab08dbb09925f3f435dfa2f0ba3e45b6eb90"
	// Attribution is VB-Audio's required notice.
	Attribution = "VB-CABLE is donationware by VB-Audio (www.vb-cable.com); companies need a licence per PC."
	// inputDevice is part of VB-CABLE's playback endpoint name.
	inputDevice = "CABLE Input"
	maxPackage  = 16 << 20
)

func programData() string {
	if base := os.Getenv("ProgramData"); base != "" {
		return base
	}
	return `C:\ProgramData`
}

// markerPath records that DeskFerry installed VB-CABLE, so DeskFerry only
// removes a copy it installed itself.
func markerPath() string {
	return filepath.Join(programData(), "DeskFerry", "vbcable-installed-by-deskferry")
}

// Installed reports whether VB-CABLE's endpoint exists.
func Installed() bool {
	outputs, err := winaudio.Devices(false)
	if err != nil {
		return false
	}
	for _, name := range outputs {
		if strings.Contains(strings.ToLower(name), strings.ToLower(inputDevice)) {
			return true
		}
	}
	return false
}

// InstalledByDeskFerry reports whether DeskFerry installed it.
func InstalledByDeskFerry() bool {
	_, err := os.Stat(markerPath())
	return err == nil
}

// Install downloads, verifies and silently installs VB-CABLE. It needs
// administrator rights. client fetches the package (it should use the
// configured proxy). It keeps the user's default output and microphone,
// which Windows may switch to the new device. It reports whether a restart is
// needed before the device appears.
func Install(ctx context.Context, client *http.Client, logf func(string, ...any)) (restartNeeded bool, err error) {
	if Installed() {
		return false, nil
	}
	work := filepath.Join(programData(), "DeskFerry", "vbcable-setup")
	if err := os.RemoveAll(work); err != nil {
		return false, err
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		return false, err
	}
	defer os.RemoveAll(work)
	archive := filepath.Join(work, "VBCABLE_Driver_Pack.zip")
	if err := download(ctx, client, archive); err != nil {
		return false, err
	}
	if err := extract(archive, work); err != nil {
		return false, err
	}
	output, microphone, _ := winaudio.DefaultEndpoints()
	if err := runSetup(ctx, work, "-i", "-h"); err != nil {
		return false, fmt.Errorf("VB-CABLE setup failed: %w", err)
	}
	logf("VB-CABLE setup finished")
	// Windows may have made the new cable the default device, which would
	// silence this PC; put the previous defaults back.
	for _, id := range []string{output, microphone} {
		if err := winaudio.SetDefaultEndpoint(id); err != nil {
			logf("could not restore a default audio device: %v", err)
		}
	}
	if err := os.WriteFile(markerPath(), []byte(time.Now().Format(time.RFC3339)+"\n"), 0o644); err != nil {
		logf("could not record the VB-CABLE install: %v", err)
	}
	// The device usually appears at once; otherwise after a restart.
	for range 10 {
		if Installed() {
			return false, nil
		}
		time.Sleep(time.Second)
	}
	return true, nil
}

// Uninstall removes VB-CABLE if DeskFerry installed it.
func Uninstall(ctx context.Context, client *http.Client) error {
	if !InstalledByDeskFerry() {
		return nil
	}
	work := filepath.Join(programData(), "DeskFerry", "vbcable-setup")
	if err := os.RemoveAll(work); err != nil {
		return err
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(work)
	archive := filepath.Join(work, "VBCABLE_Driver_Pack.zip")
	if err := download(ctx, client, archive); err != nil {
		return err
	}
	if err := extract(archive, work); err != nil {
		return err
	}
	if err := runSetup(ctx, work, "-u", "-h"); err != nil {
		return fmt.Errorf("VB-CABLE uninstall failed: %w", err)
	}
	return os.Remove(markerPath())
}

// runSetup runs the pack's 64-bit installer, renamed setup.exe, in work.
// Started under its own name, VBCABLE_Setup_x64.exe, the process DeskFerry
// waited on vanished ("WaitForSingleObject: The handle is invalid") and
// nothing was installed; as setup.exe it installs silently and exits 0.
func runSetup(ctx context.Context, work string, args ...string) error {
	setup := filepath.Join(work, "setup.exe")
	if err := os.Rename(filepath.Join(work, "VBCABLE_Setup_x64.exe"), setup); err != nil {
		return err
	}
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	command := exec.CommandContext(runCtx, setup, args...)
	command.Dir = work
	if out, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("%v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func download(ctx context.Context, client *http.Client, path string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, PackageURL, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("download VB-CABLE: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("download VB-CABLE: %s", response.Status)
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	hash := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(response.Body, maxPackage))
	closeErr := file.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != PackageSHA256 {
		return fmt.Errorf("the VB-CABLE download has SHA-256 %s, not the expected %s; VB-Audio may have published a new version", got, PackageSHA256)
	}
	return nil
}

// extract unpacks the package's flat file list into dir.
func extract(archive, dir string) error {
	reader, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer reader.Close()
	for _, file := range reader.File {
		name := filepath.Base(file.Name)
		if name != file.Name || strings.ContainsAny(name, `\/:`) || file.FileInfo().IsDir() {
			return errors.New("unexpected entry in the VB-CABLE package: " + file.Name)
		}
		in, err := file.Open()
		if err != nil {
			return err
		}
		out, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			in.Close()
			return err
		}
		_, copyErr := io.Copy(out, io.LimitReader(in, maxPackage))
		in.Close()
		if closeErr := out.Close(); copyErr == nil {
			copyErr = closeErr
		}
		if copyErr != nil {
			return copyErr
		}
	}
	return nil
}
