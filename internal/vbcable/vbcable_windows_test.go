//go:build windows

package vbcable

import (
	"archive/zip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// rewriteTransport sends every request to the test server.
type rewriteTransport struct{ target string }

func (r rewriteTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	clone := request.Clone(request.Context())
	clone.URL.Scheme, clone.URL.Host = "http", strings.TrimPrefix(r.target, "http://")
	return http.DefaultTransport.RoundTrip(clone)
}

func TestDownloadRefusesAnUnexpectedPackage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not the VB-CABLE package"))
	}))
	defer server.Close()
	client := &http.Client{Transport: rewriteTransport{target: server.URL}}
	err := download(context.Background(), client, filepath.Join(t.TempDir(), "pack.zip"))
	if err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("download = %v; want a checksum refusal", err)
	}
}

func TestExtractRefusesPathsOutsideTheFolder(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "pack.zip")
	file, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	entry, _ := writer.Create("../escape.exe")
	_, _ = entry.Write([]byte("x"))
	_ = writer.Close()
	_ = file.Close()
	if err := extract(archive, filepath.Join(dir, "out")); err == nil {
		t.Fatal("an entry outside the folder was extracted")
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.exe")); err == nil {
		t.Fatal("the escaping entry was written")
	}
}
