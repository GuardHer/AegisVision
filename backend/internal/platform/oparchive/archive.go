package oparchive

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"gopkg.in/yaml.v3"

	"aegisvision/backend/internal/domain"
)

const DefaultMaxExtractBytes int64 = 2 * 1024 * 1024 * 1024 // 2 GiB

// ValidateOperatorArchive streams an .aegisop.tar.gz reader, computes its SHA-256 and raw size,
// enforces tar security (no traversal, symlinks, hardlinks, or oversized payloads), and parses
// and validates root operator.yaml + entrypoint file existence.
func ValidateOperatorArchive(r io.Reader, maxExtractBytes int64) (*domain.OperatorManifest, string, int64, error) {
	if maxExtractBytes <= 0 {
		maxExtractBytes = DefaultMaxExtractBytes
	}

	hasher := sha256.New()
	counter := &countingReader{r: io.TeeReader(r, hasher)}

	gz, err := gzip.NewReader(counter)
	if err != nil {
		return nil, "", 0, fmt.Errorf("open gzip stream: %w", err)
	}
	defer func() { _ = gz.Close() }()

	const maxArchiveEntries = 10000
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
			return nil, "", 0, fmt.Errorf("read tar entry: %w", err)
		}
		entryCount++
		if entryCount > maxArchiveEntries {
			return nil, "", 0, fmt.Errorf("archive entry count exceeds limit %d", maxArchiveEntries)
		}

		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			return nil, "", 0, fmt.Errorf("symlink or hardlink forbidden in archive: %q", hdr.Name)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeDir {
			return nil, "", 0, fmt.Errorf("unsupported tar entry type %d for %q", hdr.Typeflag, hdr.Name)
		}
		if hdr.Typeflag == tar.TypeDir {
			trimmed := strings.TrimRight(strings.ReplaceAll(hdr.Name, "\\", "/"), "/")
			if trimmed == "" || trimmed == "." {
				continue
			}
		}

		cleanName, err := domain.CleanArchivePath(hdr.Name)
		if err != nil {
			return nil, "", 0, err
		}

		if hdr.Typeflag == tar.TypeReg {
			if hdr.Size < 0 {
				return nil, "", 0, fmt.Errorf("negative file size in archive: %q", cleanName)
			}
			totalExtracted += hdr.Size
			if totalExtracted > maxExtractBytes {
				return nil, "", 0, fmt.Errorf("archive extracted size %d exceeds limit %d", totalExtracted, maxExtractBytes)
			}
			files[cleanName] = struct{}{}
			if cleanName == "operator.yaml" {
				if hdr.Size > 2*1024*1024 {
					return nil, "", 0, fmt.Errorf("operator.yaml exceeds 2MB limit")
				}
				manifestBytes, err = io.ReadAll(io.LimitReader(tr, hdr.Size+1))
				if err != nil {
					return nil, "", 0, fmt.Errorf("read operator.yaml: %w", err)
				}
			}
		}
	}

	// Drain any trailing gzip footer bytes so sha256 & byte count cover the entire raw stream.
	_, _ = io.Copy(io.Discard, counter)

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

	entryRel := manifest.EntrypointRelPath()
	if _, ok := files[entryRel]; !ok {
		return nil, "", 0, fmt.Errorf("archive missing entrypoint file %q", entryRel)
	}

	return &manifest, hex.EncodeToString(hasher.Sum(nil)), counter.n, nil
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
