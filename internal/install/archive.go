package install

import (
	"archive/tar"
	"archive/zip"
	"compress/bzip2"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// IsArchive checks if an asset filename indicates a supported archive format.
func IsArchive(filename string) bool {
	lower := strings.ToLower(filename)
	archiveExts := []string{
		".tar.gz", ".tgz", ".tar.bz2", ".tbz2", ".zip", ".gz",
	}
	for _, ext := range archiveExts {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

// ExtractBinaryFromArchive extracts the binary named binaryName from archivePath into destPath.
func ExtractBinaryFromArchive(archivePath, destPath, binaryName string) error {
	lower := strings.ToLower(archivePath)

	switch {
	case strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz"):
		return extractFromTarGz(archivePath, destPath, binaryName)
	case strings.HasSuffix(lower, ".tar.bz2") || strings.HasSuffix(lower, ".tbz2"):
		return extractFromTarBz2(archivePath, destPath, binaryName)
	case strings.HasSuffix(lower, ".zip"):
		return extractFromZip(archivePath, destPath, binaryName)
	case strings.HasSuffix(lower, ".gz"):
		return extractFromGz(archivePath, destPath)
	default:
		// Attempt tar.gz as fallback
		return extractFromTarGz(archivePath, destPath, binaryName)
	}
}

func extractFromTarReader(tr *tar.Reader, destPath, binaryName string) error {
	var foundFiles []string

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("error reading tar archive: %w", err)
		}

		if hdr.Typeflag == tar.TypeReg || hdr.Typeflag == tar.TypeRegA || hdr.Typeflag == 0 {
			cleanName := filepath.Clean(hdr.Name)
			foundFiles = append(foundFiles, cleanName)
			base := filepath.Base(cleanName)

			if base == binaryName || cleanName == binaryName {
				out, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
				if err != nil {
					return fmt.Errorf("failed to create destination file: %w", err)
				}
				_, copyErr := io.Copy(out, tr)
				closeErr := out.Close()
				if copyErr != nil {
					return fmt.Errorf("failed writing extracted binary: %w", copyErr)
				}
				if closeErr != nil {
					return closeErr
				}
				return nil
			}
		}
	}

	return fmt.Errorf("binary %q not found in archive. Files found in archive:\n  - %s",
		binaryName, strings.Join(foundFiles, "\n  - "))
}

func extractFromTarGz(archivePath, destPath, binaryName string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("failed to open archive %s: %w", archivePath, err)
	}
	defer f.Close()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("failed to initialize gzip reader: %w", err)
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
	return extractFromTarReader(tr, destPath, binaryName)
}

func extractFromTarBz2(archivePath, destPath, binaryName string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("failed to open archive %s: %w", archivePath, err)
	}
	defer f.Close()

	bzr := bzip2.NewReader(f)
	tr := tar.NewReader(bzr)
	return extractFromTarReader(tr, destPath, binaryName)
}

func extractFromZip(archivePath, destPath, binaryName string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("failed to open zip archive %s: %w", archivePath, err)
	}
	defer zr.Close()

	var foundFiles []string
	for _, file := range zr.File {
		if file.FileInfo().IsDir() {
			continue
		}
		cleanName := filepath.Clean(file.Name)
		foundFiles = append(foundFiles, cleanName)
		base := filepath.Base(cleanName)

		if base == binaryName || cleanName == binaryName {
			rc, err := file.Open()
			if err != nil {
				return fmt.Errorf("failed opening entry %s: %w", file.Name, err)
			}
			out, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
			if err != nil {
				_ = rc.Close()
				return fmt.Errorf("failed creating destination file: %w", err)
			}
			_, copyErr := io.Copy(out, rc)
			_ = rc.Close()
			closeErr := out.Close()
			if copyErr != nil {
				return fmt.Errorf("failed writing extracted binary: %w", copyErr)
			}
			return closeErr
		}
	}

	return fmt.Errorf("binary %q not found in zip archive. Files found:\n  - %s",
		binaryName, strings.Join(foundFiles, "\n  - "))
}

func extractFromGz(archivePath, destPath string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("failed to open gzip archive %s: %w", archivePath, err)
	}
	defer f.Close()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("failed to initialize gzip reader: %w", err)
	}
	defer gzr.Close()

	out, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return fmt.Errorf("failed to create destination file: %w", err)
	}
	defer out.Close()

	_, err = io.Copy(out, gzr)
	return err
}
