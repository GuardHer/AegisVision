package agent

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"aegisvision/backend/internal/domain"
)

const (
	maxOperatorExtractBytes int64 = 2 * 1024 * 1024 * 1024 // 2 GiB
	shaMarkerFile                 = ".sha256"
)

// OperatorCache manages SHA-256 verified local extraction of operator .aegisop.tar.gz packages.
type OperatorCache struct {
	rootDir    string
	httpClient *http.Client
	mu         sync.Mutex
}

// NewOperatorCache initializes a local operator cache directory.
func NewOperatorCache(rootDir string) (*OperatorCache, error) {
	if strings.TrimSpace(rootDir) == "" {
		return nil, errors.New("operator cache rootDir is required")
	}
	abs, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, fmt.Errorf("resolve operator cache dir: %w", err)
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return nil, fmt.Errorf("create operator cache dir: %w", err)
	}
	return &OperatorCache{
		rootDir:    abs,
		httpClient: &http.Client{Timeout: 5 * time.Minute},
	}, nil
}

// EnsureDownloaded returns the verified local directory for operatorVersionID,
// downloading and extracting from downloadURL if not already cached with matching SHA-256.
func (c *OperatorCache) EnsureDownloaded(ctx context.Context, operatorVersionID, downloadURL, expectedSHA256 string) (string, error) {
	if strings.TrimSpace(operatorVersionID) == "" {
		return "", errors.New("operatorVersionID is required")
	}
	safeID := sanitizeCacheID(operatorVersionID)
	targetDir := filepath.Join(c.rootDir, safeID)
	markerPath := filepath.Join(targetDir, shaMarkerFile)
	wantSHA := strings.ToLower(strings.TrimSpace(expectedSHA256))

	c.mu.Lock()
	defer c.mu.Unlock()

	// #nosec G304 -- markerPath is strictly inside managed cache root using sanitized version ID
	if existing, err := os.ReadFile(markerPath); err == nil {
		got := strings.ToLower(strings.TrimSpace(string(existing)))
		if got != "" && (wantSHA == "" || got == wantSHA) {
			if _, statErr := os.Stat(filepath.Join(targetDir, "operator.yaml")); statErr == nil {
				return targetDir, nil
			}
		}
	}

	if strings.TrimSpace(downloadURL) == "" {
		return "", fmt.Errorf("operator %s not cached and download_url is empty", operatorVersionID)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return "", fmt.Errorf("build download request: %w", err)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("download operator archive: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("download operator archive HTTP %d", resp.StatusCode)
	}

	tmpArchive, err := os.CreateTemp(c.rootDir, "dl-*.pkg")
	if err != nil {
		return "", fmt.Errorf("create temp archive: %w", err)
	}
	tmpArchivePath := tmpArchive.Name()
	defer func() { _ = os.Remove(tmpArchivePath) }()

	hasher := sha256.New()
	limited := io.LimitReader(resp.Body, maxOperatorExtractBytes+1)
	written, err := io.Copy(tmpArchive, io.TeeReader(limited, hasher))
	if err != nil {
		_ = tmpArchive.Close()
		return "", fmt.Errorf("stream operator archive: %w", err)
	}
	if written > maxOperatorExtractBytes {
		_ = tmpArchive.Close()
		return "", fmt.Errorf("downloaded operator archive exceeds limit %d bytes", maxOperatorExtractBytes)
	}
	if err := tmpArchive.Close(); err != nil {
		return "", fmt.Errorf("close temp archive: %w", err)
	}

	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	if wantSHA != "" && actualSHA != wantSHA {
		return "", fmt.Errorf("sha256 mismatch: expected %s, got %s", wantSHA, actualSHA)
	}

	stageDir, err := os.MkdirTemp(c.rootDir, "stage-"+safeID+"-")
	if err != nil {
		return "", fmt.Errorf("create staging dir: %w", err)
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageDir)
		}
	}()

	if err := extractSafeArchive(tmpArchivePath, stageDir, maxOperatorExtractBytes); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(stageDir, shaMarkerFile), []byte(actualSHA), 0o600); err != nil {
		return "", fmt.Errorf("write sha marker: %w", err)
	}

	_ = os.RemoveAll(targetDir)
	if err := os.Rename(stageDir, targetDir); err != nil {
		return "", fmt.Errorf("commit operator cache dir: %w", err)
	}
	cleanupStage = false
	return targetDir, nil
}

// LocalDir returns the cached directory path if already present on disk.
func (c *OperatorCache) LocalDir(operatorVersionID string) (string, bool) {
	targetDir := filepath.Join(c.rootDir, sanitizeCacheID(operatorVersionID))
	if _, err := os.Stat(filepath.Join(targetDir, "operator.yaml")); err == nil {
		return targetDir, true
	}
	return "", false
}

func extractSafeArchive(archivePath, destDir string, maxBytes int64) error {
	f, err := os.Open(archivePath) // #nosec G304 -- temp file created by OperatorCache
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	var magic [2]byte
	n, readErr := io.ReadFull(f, magic[:])
	_ = f.Close()
	if readErr != nil || n < 2 {
		return fmt.Errorf("read archive header: %w", readErr)
	}
	if magic[0] == 'P' && magic[1] == 'K' {
		return extractSafeZip(archivePath, destDir, maxBytes)
	}
	if magic[0] == 0x1f && magic[1] == 0x8b {
		return extractSafeTarGz(archivePath, destDir, maxBytes)
	}
	return errors.New("unsupported operator archive format: expected .tar.gz or .zip")
}

func extractSafeZip(archivePath, destDir string, maxBytes int64) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("open zip: %w", err)
	}
	defer func() { _ = zr.Close() }()

	const maxArchiveEntries = 10000
	if len(zr.File) > maxArchiveEntries {
		return fmt.Errorf("archive entry count exceeds limit %d", maxArchiveEntries)
	}

	var total int64
	cleanDest := filepath.Clean(destDir) + string(os.PathSeparator)

	for _, zf := range zr.File {
		mode := zf.Mode()
		if mode&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink forbidden in zip archive: %q", zf.Name)
		}
		isDir := zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/")
		if isDir {
			trimmed := strings.TrimRight(strings.ReplaceAll(zf.Name, "\\", "/"), "/")
			if trimmed == "" || trimmed == "." {
				continue
			}
		} else if !mode.IsRegular() && mode != 0 {
			return fmt.Errorf("unsupported zip entry mode %v for %q", mode, zf.Name)
		}

		rel, err := domain.CleanArchivePath(zf.Name)
		if err != nil {
			return err
		}
		outPath := filepath.Join(destDir, filepath.FromSlash(rel))
		if !strings.HasPrefix(filepath.Clean(outPath), cleanDest) {
			return fmt.Errorf("archive path escapes dest: %q", zf.Name)
		}

		if isDir {
			if err := os.MkdirAll(outPath, 0o750); err != nil {
				return fmt.Errorf("mkdir %s: %w", rel, err)
			}
			continue
		}

		if err := os.MkdirAll(filepath.Dir(outPath), 0o750); err != nil {
			return fmt.Errorf("mkdir parent for %s: %w", rel, err)
		}
		rc, err := zf.Open()
		if err != nil {
			return fmt.Errorf("open zip entry %s: %w", rel, err)
		}
		outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- validated inside destDir
		if err != nil {
			_ = rc.Close()
			return fmt.Errorf("create %s: %w", rel, err)
		}
		remain := maxBytes - total
		written, copyErr := io.Copy(outFile, io.LimitReader(rc, remain+1))
		_ = rc.Close()
		closeErr := outFile.Close()
		if copyErr != nil {
			return fmt.Errorf("write %s: %w", rel, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close %s: %w", rel, closeErr)
		}
		total += written
		if total > maxBytes {
			return fmt.Errorf("archive extracted size exceeds %d bytes", maxBytes)
		}
	}
	return nil
}

func extractSafeTarGz(archivePath, destDir string, maxBytes int64) error {
	f, err := os.Open(archivePath) // #nosec G304 -- temp file created by OperatorCache
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("open gzip: %w", err)
	}
	defer func() { _ = gz.Close() }()

	const maxArchiveEntries = 10000
	tr := tar.NewReader(gz)
	var total int64
	entryCount := 0
	cleanDest := filepath.Clean(destDir) + string(os.PathSeparator)

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar entry: %w", err)
		}
		entryCount++
		if entryCount > maxArchiveEntries {
			return fmt.Errorf("archive entry count exceeds limit %d", maxArchiveEntries)
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			return fmt.Errorf("symlink or hardlink forbidden in archive: %q", hdr.Name)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeDir {
			return fmt.Errorf("unsupported tar entry type %d for %q", hdr.Typeflag, hdr.Name)
		}
		if hdr.Typeflag == tar.TypeDir {
			trimmed := strings.TrimRight(strings.ReplaceAll(hdr.Name, "\\", "/"), "/")
			if trimmed == "" || trimmed == "." {
				continue
			}
		}

		rel, err := domain.CleanArchivePath(hdr.Name)
		if err != nil {
			return err
		}
		outPath := filepath.Join(destDir, filepath.FromSlash(rel))
		if !strings.HasPrefix(filepath.Clean(outPath), cleanDest) {
			return fmt.Errorf("archive path escapes dest: %q", hdr.Name)
		}

		if hdr.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(outPath, 0o750); err != nil {
				return fmt.Errorf("mkdir %s: %w", rel, err)
			}
			continue
		}
		if hdr.Size < 0 {
			return fmt.Errorf("negative file size in archive: %q", hdr.Name)
		}

		total += hdr.Size
		if total > maxBytes {
			return fmt.Errorf("archive extracted size exceeds %d bytes", maxBytes)
		}
		if err := os.MkdirAll(filepath.Dir(outPath), 0o750); err != nil {
			return fmt.Errorf("mkdir parent for %s: %w", rel, err)
		}
		outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- validated inside destDir
		if err != nil {
			return fmt.Errorf("create %s: %w", rel, err)
		}
		if _, err := io.Copy(outFile, io.LimitReader(tr, hdr.Size)); err != nil {
			_ = outFile.Close()
			return fmt.Errorf("write %s: %w", rel, err)
		}
		if err := outFile.Close(); err != nil {
			return fmt.Errorf("close %s: %w", rel, err)
		}
	}
	return nil
}

func sanitizeCacheID(id string) string {
	var b strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}
