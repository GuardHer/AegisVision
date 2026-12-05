package oparchive

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"aegisvision/backend/internal/domain"
)

const (
	DefaultMaxExtractBytes int64 = 2 * 1024 * 1024 * 1024 // 2 GiB
	maxArchiveEntries            = 10000
	maxManifestBytes       int64 = 2 * 1024 * 1024 // 2 MiB
)

// ArchiveFormat identifies the container format of an operator package.
type ArchiveFormat string

const (
	FormatTarGz ArchiveFormat = "tar.gz"
	FormatZip   ArchiveFormat = "zip"
)

// DetectFormat inspects the leading magic bytes of an operator archive.
func DetectFormat(header []byte) (ArchiveFormat, error) {
	if len(header) >= 2 && header[0] == 0x1f && header[1] == 0x8b {
		return FormatTarGz, nil
	}
	if len(header) >= 2 && header[0] == 'P' && header[1] == 'K' {
		return FormatZip, nil
	}
	return "", errors.New("unsupported operator archive format: expected .tar.gz or .zip")
}

// ValidateOperatorArchive validates a .tar.gz (.aegisop.tar.gz) or .zip operator archive,
// computes its SHA-256 and raw size, enforces archive security (no traversal, symlinks,
// hardlinks, entry-count DoS, or oversized payloads), and parses root operator.yaml + entrypoint.
func ValidateOperatorArchive(r io.Reader, maxExtractBytes int64) (*domain.OperatorManifest, string, int64, error) {
	if maxExtractBytes <= 0 {
		maxExtractBytes = DefaultMaxExtractBytes
	}

	hasher := sha256.New()
	counter := &countingReader{r: io.TeeReader(r, hasher)}
	br := bufio.NewReader(counter)

	magic, err := br.Peek(4)
	if err != nil && !errors.Is(err, io.EOF) && len(magic) < 2 {
		return nil, "", 0, fmt.Errorf("read archive header: %w", err)
	}
	format, err := DetectFormat(magic)
	if err != nil {
		return nil, "", 0, err
	}

	var (
		files         map[string]struct{}
		manifestBytes []byte
	)
	switch format {
	case FormatTarGz:
		files, manifestBytes, err = inspectTarGz(br, maxExtractBytes)
		if err != nil {
			return nil, "", 0, err
		}
		// Drain any trailing gzip footer bytes so sha256 & byte count cover the entire raw stream.
		_, _ = io.Copy(io.Discard, br)
	case FormatZip:
		raw, readErr := io.ReadAll(io.LimitReader(br, maxExtractBytes+1))
		if readErr != nil {
			return nil, "", 0, fmt.Errorf("read zip archive: %w", readErr)
		}
		if int64(len(raw)) > maxExtractBytes {
			return nil, "", 0, fmt.Errorf("zip archive size exceeds limit %d", maxExtractBytes)
		}
		files, manifestBytes, err = inspectZip(raw, maxExtractBytes)
		if err != nil {
			return nil, "", 0, err
		}
	default:
		return nil, "", 0, fmt.Errorf("unsupported archive format %q", format)
	}

	if len(manifestBytes) == 0 {
		return nil, "", 0, fmt.Errorf("archive must contain operator.yaml at root")
	}

	var manifest domain.OperatorManifest
	if err := yaml.Unmarshal(manifestBytes, &manifest); err != nil {
		return nil, "", 0, fmt.Errorf("parse operator.yaml: %w", err)
	}
	if err := domain.ValidateOperatorManifest(&manifest); err != nil {
		return nil, "", 0, fmt.Errorf("invalid operator.yaml: %w", err)
	}

	if !manifest.HasEntrypointFile(files) {
		return nil, "", 0, fmt.Errorf("archive missing entrypoint module for %q (expected .so, .pyc, or .py)", manifest.Entrypoint)
	}

	return &manifest, hex.EncodeToString(hasher.Sum(nil)), counter.n, nil
}

func inspectTarGz(r io.Reader, maxExtractBytes int64) (map[string]struct{}, []byte, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, nil, fmt.Errorf("open gzip stream: %w", err)
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)
	var totalExtracted int64
	entryCount := 0
	files := make(map[string]struct{})
	var manifestBytes []byte

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("read tar entry: %w", err)
		}
		entryCount++
		if entryCount > maxArchiveEntries {
			return nil, nil, fmt.Errorf("archive entry count exceeds limit %d", maxArchiveEntries)
		}

		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			return nil, nil, fmt.Errorf("symlink or hardlink forbidden in archive: %q", hdr.Name)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeDir {
			return nil, nil, fmt.Errorf("unsupported tar entry type %d for %q", hdr.Typeflag, hdr.Name)
		}
		if hdr.Typeflag == tar.TypeDir {
			trimmed := strings.TrimRight(strings.ReplaceAll(hdr.Name, "\\", "/"), "/")
			if trimmed == "" || trimmed == "." {
				continue
			}
		}

		cleanName, err := domain.CleanArchivePath(hdr.Name)
		if err != nil {
			return nil, nil, err
		}

		if hdr.Typeflag == tar.TypeReg {
			if hdr.Size < 0 {
				return nil, nil, fmt.Errorf("negative file size in archive: %q", cleanName)
			}
			totalExtracted += hdr.Size
			if totalExtracted > maxExtractBytes {
				return nil, nil, fmt.Errorf("archive extracted size %d exceeds limit %d", totalExtracted, maxExtractBytes)
			}
			files[cleanName] = struct{}{}
			if cleanName == "operator.yaml" {
				if hdr.Size > maxManifestBytes {
					return nil, nil, fmt.Errorf("operator.yaml exceeds 2MB limit")
				}
				manifestBytes, err = io.ReadAll(io.LimitReader(tr, hdr.Size+1))
				if err != nil {
					return nil, nil, fmt.Errorf("read operator.yaml: %w", err)
				}
			}
		}
	}
	return files, manifestBytes, nil
}

func inspectZip(raw []byte, maxExtractBytes int64) (map[string]struct{}, []byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, nil, fmt.Errorf("open zip archive: %w", err)
	}
	if len(zr.File) > maxArchiveEntries {
		return nil, nil, fmt.Errorf("archive entry count exceeds limit %d", maxArchiveEntries)
	}

	var totalExtracted int64
	files := make(map[string]struct{})
	var manifestBytes []byte

	for _, zf := range zr.File {
		mode := zf.Mode()
		if mode&os.ModeSymlink != 0 {
			return nil, nil, fmt.Errorf("symlink forbidden in zip archive: %q", zf.Name)
		}
		isDir := zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/")
		if isDir {
			trimmed := strings.TrimRight(strings.ReplaceAll(zf.Name, "\\", "/"), "/")
			if trimmed == "" || trimmed == "." {
				continue
			}
		} else if !mode.IsRegular() && mode != 0 {
			return nil, nil, fmt.Errorf("unsupported zip entry mode %v for %q", mode, zf.Name)
		}

		cleanName, err := domain.CleanArchivePath(zf.Name)
		if err != nil {
			return nil, nil, err
		}
		if isDir {
			continue
		}

		// #nosec G115 -- maxExtractBytes is validated > 0 at entry
		if zf.UncompressedSize64 > uint64(maxExtractBytes) {
			return nil, nil, fmt.Errorf("archive extracted size exceeds limit %d", maxExtractBytes)
		}
		// #nosec G115 -- bounded by maxExtractBytes above
		totalExtracted += int64(zf.UncompressedSize64)
		if totalExtracted > maxExtractBytes {
			return nil, nil, fmt.Errorf("archive extracted size %d exceeds limit %d", totalExtracted, maxExtractBytes)
		}

		files[cleanName] = struct{}{}
		if cleanName == "operator.yaml" {
			if zf.UncompressedSize64 > uint64(maxManifestBytes) {
				return nil, nil, fmt.Errorf("operator.yaml exceeds 2MB limit")
			}
			rc, err := zf.Open()
			if err != nil {
				return nil, nil, fmt.Errorf("open operator.yaml in zip: %w", err)
			}
			manifestBytes, err = io.ReadAll(io.LimitReader(rc, maxManifestBytes+1))
			_ = rc.Close()
			if err != nil {
				return nil, nil, fmt.Errorf("read operator.yaml in zip: %w", err)
			}
			if int64(len(manifestBytes)) > maxManifestBytes {
				return nil, nil, fmt.Errorf("operator.yaml exceeds 2MB limit")
			}
		}
	}
	return files, manifestBytes, nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
