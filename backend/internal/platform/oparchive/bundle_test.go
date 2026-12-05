package oparchive

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func buildTestOperatorZipBytes(t *testing.T, opKey, version string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	manifest := "schema_version: '1.0'\n" +
		"operator_key: " + opKey + "\n" +
		"name: Test " + opKey + "\n" +
		"version: " + version + "\n" +
		"role: base_ai\n" +
		"category: safety\n" +
		"arch: any\n" +
		"accelerator: cpu\n" +
		"runtime_api_version: '1.0'\n" +
		"entrypoint: main:Operator\n" +
		"io_spec:\n" +
		"  inputs:\n" +
		"    - name: frame\n" +
		"      type: image\n" +
		"      required: true\n" +
		"  outputs:\n" +
		"    - name: detections\n" +
		"      type: detections\n" +
		"      labels: [person]\n"

	w, err := zw.Create("operator.yaml")
	if err != nil {
		t.Fatalf("create operator.yaml: %v", err)
	}
	if _, err := w.Write([]byte(manifest)); err != nil {
		t.Fatalf("write operator.yaml: %v", err)
	}

	w2, err := zw.Create("main.py")
	if err != nil {
		t.Fatalf("create main.py: %v", err)
	}
	if _, err := w2.Write([]byte("class Operator: pass\n")); err != nil {
		t.Fatalf("write main.py: %v", err)
	}

	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func TestExtractPackages_SingleOperatorZip(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "person_det_1.0.0.zip")
	if err := os.WriteFile(path, buildTestOperatorZipBytes(t, "person_det", "1.0.0"), 0o600); err != nil {
		t.Fatal(err)
	}

	pkgs, cleanup, err := ExtractPackages(path, "person_det_1.0.0.zip", DefaultMaxBundleBytes)
	defer cleanup()
	if err != nil {
		t.Fatalf("ExtractPackages failed: %v", err)
	}
	if len(pkgs) != 1 {
		t.Fatalf("expected 1 package, got %d", len(pkgs))
	}
	if pkgs[0].Err != nil {
		t.Fatalf("unexpected pkg err: %v", pkgs[0].Err)
	}
	if pkgs[0].Manifest.OperatorKey != "person_det" || pkgs[0].Manifest.Version != "1.0.0" {
		t.Fatalf("unexpected manifest: %+v", pkgs[0].Manifest)
	}
	if pkgs[0].Format != FormatZip {
		t.Fatalf("expected FormatZip, got %s", pkgs[0].Format)
	}
}

func TestExtractPackages_MultiOperatorBundleWithOneInvalid(t *testing.T) {
	tmp := t.TempDir()
	bundlePath := filepath.Join(tmp, "aegis-operators-bundle.zip")

	f, err := os.Create(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)

	bw, _ := zw.Create("bundle.yaml")
	_, _ = bw.Write([]byte("schema_version: '1.0'\npackages: []\n"))

	p1, _ := zw.Create("person_det_1.0.0.zip")
	_, _ = p1.Write(buildTestOperatorZipBytes(t, "person_det", "1.0.0"))

	p2, _ := zw.Create("helmet_cls_1.0.1.zip")
	_, _ = p2.Write(buildTestOperatorZipBytes(t, "helmet_cls", "1.0.1"))

	pBad, _ := zw.Create("broken_op.zip")
	_, _ = pBad.Write([]byte("not a valid zip"))

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	pkgs, cleanup, err := ExtractPackages(bundlePath, "aegis-operators-bundle.zip", DefaultMaxBundleBytes)
	defer cleanup()
	if err != nil {
		t.Fatalf("ExtractPackages bundle failed: %v", err)
	}
	if len(pkgs) != 3 {
		t.Fatalf("expected 3 packages, got %d", len(pkgs))
	}

	validCount := 0
	invalidCount := 0
	for _, p := range pkgs {
		if p.Err == nil {
			validCount++
		} else {
			invalidCount++
		}
	}
	if validCount != 2 || invalidCount != 1 {
		t.Fatalf("expected 2 valid + 1 invalid, got %d valid + %d invalid", validCount, invalidCount)
	}
}
