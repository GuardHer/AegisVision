package oparchive

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"aegisvision/backend/internal/domain"
)

const (
	// DefaultMaxBundleBytes caps the total extracted size across all packages in a bundle.
	DefaultMaxBundleBytes int64 = 2 * 1024 * 1024 * 1024 // 2 GiB
	maxBundlePackages           = 100
)

// ExtractedPackage represents a single operator archive discovered either directly from
// an uploaded file or extracted from a multi-operator bundle (.zip).
type ExtractedPackage struct {
	// SourceFilename is the display filename (e.g. "helmet_cls_v1.0.0.zip" or "bundle.zip/helmet_cls_v1.0.0.zip").
	SourceFilename string
	// FilePath points to the on-disk archive file ready to be streamed to ObjectStorage.
	// Empty when Err is non-nil and extraction itself failed.
	FilePath string
	// Format is FormatZip or FormatTarGz when valid.
	Format ArchiveFormat
	// Manifest, SHA256, and SizeBytes are populated when Err == nil.
	Manifest  *domain.OperatorManifest
	SHA256    string
	SizeBytes int64
	// Err holds any validation or extraction error for this specific package.
	Err error
}

// PackageKey returns a stable identifier for selecting/filtering this package in batch imports.
func (p *ExtractedPackage) PackageKey() string {
	if p.Manifest == nil {
		return p.SourceFilename
	}
	return fmt.Sprintf("%s@%s/%s/%s", p.Manifest.OperatorKey, p.Manifest.Version, p.Manifest.Arch, p.Manifest.Accelerator)
}

// ExtractPackages inspects an uploaded archive file on disk.
//   - If the file is a single operator archive (.zip or .aegisop.tar.gz containing operator.yaml),
//     it validates it directly without copying.
//   - If the file is a multi-operator bundle (.zip without root operator.yaml, containing bundle.yaml
//     and/or nested .zip / .tar.gz / .tgz operator archives), it extracts each nested package into
//     a temporary directory and validates them individually.
//
// Callers must always invoke the returned cleanup function when done.
func ExtractPackages(archivePath, origFilename string, maxTotalBytes int64) ([]ExtractedPackage, func(), error) {
	noop := func() {}
	if maxTotalBytes <= 0 {
		maxTotalBytes = DefaultMaxBundleBytes
	}
	if origFilename == "" {
		origFilename = filepath.Base(archivePath)
	}

	isBundle, err := detectZipBundle(archivePath)
	if err != nil {
		return nil, noop, err
	}

	if !isBundle {
		pkg := validateSingleFile(archivePath, origFilename, DefaultMaxExtractBytes)
		return []ExtractedPackage{pkg}, noop, nil
	}

	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return nil, noop, fmt.Errorf("open operator bundle zip: %w", err)
	}
	defer func() { _ = zr.Close() }()

	tmpDir, err := os.MkdirTemp("", "aegis-opbundle-*")
	if err != nil {
		return nil, noop, fmt.Errorf("create temp dir for bundle: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }

	// Collect nested operator archive entries in deterministic order.
	var archiveEntries []*zip.File
	for _, zf := range zr.File {
		mode := zf.Mode()
		if mode&os.ModeSymlink != 0 {
			cleanup()
			return nil, noop, fmt.Errorf("symlink forbidden in operator bundle: %q", zf.Name)
		}
		if zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/") {
			continue
		}
		cleanName, cErr := domain.CleanArchivePath(zf.Name)
		if cErr != nil {
			cleanup()
			return nil, noop, cErr
		}
		lower := strings.ToLower(cleanName)
		if isNestedOperatorArchive(lower) {
			archiveEntries = append(archiveEntries, zf)
		}
	}

	if len(archiveEntries) == 0 {
		cleanup()
		return nil, noop, fmt.Errorf("operator bundle %q contains no operator packages (.zip or .aegisop.tar.gz)", origFilename)
	}
	if len(archiveEntries) > maxBundlePackages {
		cleanup()
		return nil, noop, fmt.Errorf("operator bundle exceeds maximum of %d packages", maxBundlePackages)
	}

	sort.Slice(archiveEntries, func(i, j int) bool {
		return archiveEntries[i].Name < archiveEntries[j].Name
	})

	var totalExtracted int64
	results := make([]ExtractedPackage, 0, len(archiveEntries))
	for idx, zf := range archiveEntries {
		cleanName, _ := domain.CleanArchivePath(zf.Name)
		displayName := fmt.Sprintf("%s/%s", origFilename, cleanName)
		outPath := filepath.Join(tmpDir, fmt.Sprintf("pkg_%03d_%s", idx, filepath.Base(cleanName)))

		written, copyErr := extractZipEntryToFile(zf, outPath, maxTotalBytes-totalExtracted)
		if copyErr != nil {
			results = append(results, ExtractedPackage{
				SourceFilename: displayName,
				Err:            copyErr,
			})
			continue
		}
		totalExtracted += written
		results = append(results, validateSingleFile(outPath, displayName, DefaultMaxExtractBytes))
	}

	return results, cleanup, nil
}

func isNestedOperatorArchive(lowerName string) bool {
	return strings.HasSuffix(lowerName, ".zip") ||
		strings.HasSuffix(lowerName, ".tar.gz") ||
		strings.HasSuffix(lowerName, ".tgz")
}

// detectZipBundle returns true if archivePath is a zip archive that does NOT contain a root
// operator.yaml AND contains either bundle.yaml or at least one nested .zip/.tar.gz/.tgz file.
func detectZipBundle(archivePath string) (bool, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return false, fmt.Errorf("open uploaded archive: %w", err)
	}
	var magic [4]byte
	n, _ := io.ReadFull(f, magic[:])
	_ = f.Close()

	format, err := DetectFormat(magic[:n])
	if err != nil {
		// Let single-file validation report the unsupported format cleanly.
		return false, nil
	}
	if format != FormatZip {
		return false, nil
	}

	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return false, nil
	}
	defer func() { _ = zr.Close() }()

	hasRootOperatorYAML := false
	hasBundleYAML := false
	hasNestedArchive := false

	for _, zf := range zr.File {
		if zf.FileInfo().IsDir() || strings.HasSuffix(zf.Name, "/") {
			continue
		}
		cleanName, cErr := domain.CleanArchivePath(zf.Name)
		if cErr != nil {
			continue
		}
		switch cleanName {
		case "operator.yaml":
			hasRootOperatorYAML = true
		case "bundle.yaml":
			hasBundleYAML = true
		default:
			if isNestedOperatorArchive(strings.ToLower(cleanName)) {
				hasNestedArchive = true
			}
		}
	}

	if hasRootOperatorYAML {
		return false, nil
	}
	return hasBundleYAML || hasNestedArchive, nil
}

func extractZipEntryToFile(zf *zip.File, destPath string, remainingBytes int64) (int64, error) {
	if remainingBytes <= 0 {
		return 0, fmt.Errorf("bundle extracted size exceeds limit")
	}
	rc, err := zf.Open()
	if err != nil {
		return 0, fmt.Errorf("open bundle entry %q: %w", zf.Name, err)
	}
	defer func() { _ = rc.Close() }()

	out, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, fmt.Errorf("create temp file for %q: %w", zf.Name, err)
	}
	n, copyErr := io.Copy(out, io.LimitReader(rc, remainingBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(destPath)
		return 0, fmt.Errorf("extract bundle entry %q: %w", zf.Name, copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(destPath)
		return 0, fmt.Errorf("close temp file for %q: %w", zf.Name, closeErr)
	}
	if n > remainingBytes {
		_ = os.Remove(destPath)
		return 0, fmt.Errorf("bundle extracted size exceeds limit")
	}
	return n, nil
}

func validateSingleFile(filePath, displayName string, maxExtractBytes int64) ExtractedPackage {
	pkg := ExtractedPackage{
		SourceFilename: displayName,
		FilePath:       filePath,
	}
	f, err := os.Open(filePath)
	if err != nil {
		pkg.Err = fmt.Errorf("open package file: %w", err)
		return pkg
	}
	defer func() { _ = f.Close() }()

	var magic [4]byte
	n, _ := io.ReadFull(f, magic[:])
	if format, fErr := DetectFormat(magic[:n]); fErr == nil {
		pkg.Format = format
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		pkg.Err = fmt.Errorf("rewind package file: %w", err)
		return pkg
	}

	manifest, sha256Hex, sizeBytes, err := ValidateOperatorArchive(f, maxExtractBytes)
	if err != nil {
		pkg.Err = err
		return pkg
	}
	pkg.Manifest = manifest
	pkg.SHA256 = sha256Hex
	pkg.SizeBytes = sizeBytes
	return pkg
}
