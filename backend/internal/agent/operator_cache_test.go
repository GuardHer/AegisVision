package agent

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func makeTestOpArchive(t *testing.T, entries map[string]string, evilPath string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for name, body := range entries {
		hdr := &tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(body)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write header: %v", err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatalf("write body: %v", err)
		}
	}
	if evilPath != "" {
		hdr := &tar.Header{
			Name:     evilPath,
			Mode:     0o644,
			Size:     4,
			Typeflag: tar.TypeReg,
		}
		_ = tw.WriteHeader(hdr)
		_, _ = tw.Write([]byte("evil"))
	}
	_ = tw.Close()
	_ = gw.Close()
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestOperatorCache_DownloadVerifyExtractAndCacheHit(t *testing.T) {
	archiveBytes, sha := makeTestOpArchive(t, map[string]string{
		"operator.yaml": "operator_key: person_det\n",
		"op.py":         "class PersonDetector: pass\n",
	}, "")

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(archiveBytes)
	}))
	defer srv.Close()

	cache, err := NewOperatorCache(t.TempDir())
	if err != nil {
		t.Fatalf("NewOperatorCache: %v", err)
	}

	dir1, err := cache.EnsureDownloaded(context.Background(), "ver-1", srv.URL+"/pkg.tar.gz", sha)
	if err != nil {
		t.Fatalf("EnsureDownloaded #1: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 HTTP download, got %d", hits.Load())
	}
	if _, err := os.Stat(filepath.Join(dir1, "operator.yaml")); err != nil {
		t.Fatalf("expected extracted operator.yaml: %v", err)
	}

	// Second call with matching sha256 must hit local cache without HTTP request.
	dir2, err := cache.EnsureDownloaded(context.Background(), "ver-1", srv.URL+"/pkg.tar.gz", sha)
	if err != nil {
		t.Fatalf("EnsureDownloaded #2: %v", err)
	}
	if dir1 != dir2 {
		t.Fatalf("expected same cache dir, got %s vs %s", dir1, dir2)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected cache hit (1 total download), got %d", hits.Load())
	}
}

func TestOperatorCache_RejectsSHA256MismatchAndPathTraversal(t *testing.T) {
	archiveBytes, _ := makeTestOpArchive(t, map[string]string{
		"operator.yaml": "operator_key: person_det\n",
	}, "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(archiveBytes)
	}))
	defer srv.Close()

	cache, err := NewOperatorCache(t.TempDir())
	if err != nil {
		t.Fatalf("NewOperatorCache: %v", err)
	}
	if _, err := cache.EnsureDownloaded(context.Background(), "ver-bad-sha", srv.URL, "0000000000000000000000000000000000000000000000000000000000000000"); err == nil {
		t.Fatal("expected sha256 mismatch error, got nil")
	}

	evilBytes, evilSHA := makeTestOpArchive(t, map[string]string{
		"operator.yaml": "operator_key: evil\n",
	}, "../escape.txt")
	srvEvil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(evilBytes)
	}))
	defer srvEvil.Close()

	if _, err := cache.EnsureDownloaded(context.Background(), "ver-evil", srvEvil.URL, evilSHA); err == nil {
		t.Fatal("expected path traversal rejection, got nil")
	}
}


func makeTestOpZip(t *testing.T, entries map[string]string, evilPath string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		fw, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		_, _ = fw.Write([]byte(body))
	}
	if evilPath != "" {
		fw, _ := zw.Create(evilPath)
		_, _ = fw.Write([]byte("evil"))
	}
	_ = zw.Close()
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestOperatorCache_SupportsZipExtractAndRejectsZipTraversal(t *testing.T) {
	zipBytes, sha := makeTestOpZip(t, map[string]string{
		"operator.yaml": "operator_key: person_det\n",
		"op.py":         "class PersonDetector: pass\n",
	}, "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(zipBytes)
	}))
	defer srv.Close()

	cache, err := NewOperatorCache(t.TempDir())
	if err != nil {
		t.Fatalf("NewOperatorCache: %v", err)
	}
	dir, err := cache.EnsureDownloaded(context.Background(), "ver-zip-1", srv.URL+"/pkg.zip", sha)
	if err != nil {
		t.Fatalf("EnsureDownloaded zip: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "op.py")); err != nil {
		t.Fatalf("expected extracted op.py from zip: %v", err)
	}

	evilZip, evilSHA := makeTestOpZip(t, map[string]string{
		"operator.yaml": "operator_key: evil\n",
	}, "../escape.txt")
	srvEvil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(evilZip)
	}))
	defer srvEvil.Close()

	if _, err := cache.EnsureDownloaded(context.Background(), "ver-zip-evil", srvEvil.URL, evilSHA); err == nil {
		t.Fatal("expected zip path traversal rejection, got nil")
	}
}
