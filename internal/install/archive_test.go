package install

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func createTestTarGz(t *testing.T, files map[string][]byte) string {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)

	for name, content := range files {
		hdr := &tar.Header{
			Name:     name,
			Mode:     0755,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}

	tarPath := filepath.Join(t.TempDir(), "test.tar.gz")
	if err := os.WriteFile(tarPath, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	return tarPath
}

func createTestZip(t *testing.T, files map[string][]byte) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	zipPath := filepath.Join(t.TempDir(), "test.zip")
	if err := os.WriteFile(zipPath, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	return zipPath
}

func TestExtractBinaryFromArchive_TarGz(t *testing.T) {
	files := map[string][]byte{
		"ripgrep-15.2.0-x86_64-unknown-linux-musl/rg":        []byte("binary-content-rg"),
		"ripgrep-15.2.0-x86_64-unknown-linux-musl/README.md": []byte("readme"),
	}
	tarGzPath := createTestTarGz(t, files)

	destPath := filepath.Join(t.TempDir(), "rg")
	err := ExtractBinaryFromArchive(tarGzPath, destPath, "rg")
	if err != nil {
		t.Fatalf("ExtractBinaryFromArchive failed: %v", err)
	}

	content, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "binary-content-rg" {
		t.Errorf("expected binary-content-rg, got %s", string(content))
	}

	// Missing binary
	err = ExtractBinaryFromArchive(tarGzPath, destPath, "nonexistent")
	if err == nil {
		t.Fatalf("expected error for nonexistent binary, got nil")
	}
	if !strings.Contains(err.Error(), "not found in archive") {
		t.Errorf("expected not found error message, got: %v", err)
	}
}

func TestExtractBinaryFromArchive_Zip(t *testing.T) {
	files := map[string][]byte{
		"bin/caddy": []byte("caddy-binary"),
		"config":    []byte("cfg"),
	}
	zipPath := createTestZip(t, files)

	destPath := filepath.Join(t.TempDir(), "caddy")
	err := ExtractBinaryFromArchive(zipPath, destPath, "caddy")
	if err != nil {
		t.Fatalf("ExtractBinaryFromArchive zip failed: %v", err)
	}

	content, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "caddy-binary" {
		t.Errorf("expected caddy-binary, got %s", string(content))
	}
}
