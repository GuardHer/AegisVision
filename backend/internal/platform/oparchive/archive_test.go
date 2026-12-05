package oparchive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"os"
	"testing"
)

const validManifestYAML = `schema_version: "1.0"
operator_key: "person_det"
version: "v1.0.0"
role: "base_ai"
name: "人体检测基础算法"
description: "基础人员检测"
arch: "amd64"
accelerator: "nvidia_cuda"
runtime_api_version: "1.0"
entrypoint: "op:PersonDetector"
resources:
  base_vram_mb: 380
  per_stream_vram_mb: 24
  base_ram_mb: 256
io_spec:
  inputs:
    - name: "frame"
      type: "image"
      required: true
  outputs:
    - name: "detections"
      type: "detections"
      labels: ["person"]
params_schema:
  - key: "conf_threshold"
    label: "检测灵敏度"
    label_en: "Confidence Threshold"
    type: "number"
    default: 0.45
    min: 0.1
    max: 0.95
    step: 0.05
    merge_strategy: "min"
`

type tarEntry struct {
	name     string
	body     string
	typeflag byte
	linkname string
}

func buildTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		hdr := &tar.Header{
			Name:     e.name,
			Mode:     0o644,
			Size:     int64(len(e.body)),
			Typeflag: tf,
			Linkname: e.linkname,
		}
		if tf == tar.TypeSymlink || tf == tar.TypeLink {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write header %s: %v", e.name, err)
		}
		if tf == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatalf("write body %s: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

func TestValidateOperatorArchive_Valid(t *testing.T) {
	raw := buildTarGz(t, []tarEntry{
		{name: "operator.yaml", body: validManifestYAML},
		{name: "op.py", body: "class PersonDetector:\n    pass\n"},
	})
	manifest, sha, size, err := ValidateOperatorArchive(bytes.NewReader(raw), 10*1024*1024)
	if err != nil {
		t.Fatalf("expected valid archive, got error: %v", err)
	}
	if manifest.OperatorKey != "person_det" || manifest.Role != "base_ai" {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}
	if len(sha) != 64 {
		t.Fatalf("expected 64-char sha256, got %q", sha)
	}
	if size != int64(len(raw)) {
		t.Fatalf("expected size %d, got %d", len(raw), size)
	}
	if labels := manifest.SupportedLabels(); len(labels) != 1 || labels[0] != "person" {
		t.Fatalf("unexpected labels: %v", labels)
	}
}

func TestValidateOperatorArchive_CompiledCythonSoOnly(t *testing.T) {
	raw := buildTarGz(t, []tarEntry{
		{name: "operator.yaml", body: validManifestYAML},
		{name: "op.cpython-311-x86_64-linux-gnu.so", body: "\x7fELFcompiled-so-placeholder"},
	})
	manifest, _, _, err := ValidateOperatorArchive(bytes.NewReader(raw), 10*1024*1024)
	if err != nil {
		t.Fatalf("expected compiled .so archive without .py to pass, got error: %v", err)
	}
	if manifest.OperatorKey != "person_det" {
		t.Fatalf("unexpected operator_key: %s", manifest.OperatorKey)
	}
}

func TestValidateOperatorArchive_RejectsPathTraversalAndSymlink(t *testing.T) {
	cases := []struct {
		name    string
		entries []tarEntry
	}{
		{
			name: "path traversal",
			entries: []tarEntry{
				{name: "operator.yaml", body: validManifestYAML},
				{name: "../evil.py", body: "boom"},
			},
		},
		{
			name: "absolute path",
			entries: []tarEntry{
				{name: "operator.yaml", body: validManifestYAML},
				{name: "/etc/passwd", body: "boom"},
			},
		},
		{
			name: "symlink entry",
			entries: []tarEntry{
				{name: "operator.yaml", body: validManifestYAML},
				{name: "op.py", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
			},
		},
		{
			name: "missing entrypoint",
			entries: []tarEntry{
				{name: "operator.yaml", body: validManifestYAML},
			},
		},
		{
			name: "nested operator.yaml not at root",
			entries: []tarEntry{
				{name: "person_det/operator.yaml", body: validManifestYAML},
				{name: "person_det/op.py", body: "pass"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := buildTarGz(t, tc.entries)
			if _, _, _, err := ValidateOperatorArchive(bytes.NewReader(raw), 10*1024*1024); err == nil {
				t.Fatalf("case %q: expected error, got nil", tc.name)
			}
		})
	}
}


type zipEntry struct {
	name string
	body string
	mode os.FileMode
}

func buildZip(t *testing.T, entries []zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:   e.name,
			Method: zip.Deflate,
		}
		if e.mode != 0 {
			hdr.SetMode(e.mode)
		} else {
			hdr.SetMode(0o644)
		}
		fw, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("create zip header %s: %v", e.name, err)
		}
		if _, err := fw.Write([]byte(e.body)); err != nil {
			t.Fatalf("write zip body %s: %v", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func TestValidateOperatorArchive_ZipValidAndSecurity(t *testing.T) {
	raw := buildZip(t, []zipEntry{
		{name: "operator.yaml", body: validManifestYAML},
		{name: "op.py", body: "class PersonDetector:\n    pass\n"},
	})
	manifest, sha, size, err := ValidateOperatorArchive(bytes.NewReader(raw), 10*1024*1024)
	if err != nil {
		t.Fatalf("expected valid zip archive, got error: %v", err)
	}
	if manifest.OperatorKey != "person_det" || manifest.Role != "base_ai" {
		t.Fatalf("unexpected manifest from zip: %+v", manifest)
	}
	if len(sha) != 64 || size != int64(len(raw)) {
		t.Fatalf("unexpected zip sha/size: sha=%q size=%d want=%d", sha, size, len(raw))
	}

	// Reject path traversal in zip
	evilTraversal := buildZip(t, []zipEntry{
		{name: "operator.yaml", body: validManifestYAML},
		{name: "../evil.py", body: "boom"},
	})
	if _, _, _, err := ValidateOperatorArchive(bytes.NewReader(evilTraversal), 10*1024*1024); err == nil {
		t.Fatal("expected zip path traversal rejection, got nil")
	}

	// Reject symlink in zip
	evilSymlink := buildZip(t, []zipEntry{
		{name: "operator.yaml", body: validManifestYAML},
		{name: "op.py", body: "/etc/passwd", mode: os.ModeSymlink | 0o777},
	})
	if _, _, _, err := ValidateOperatorArchive(bytes.NewReader(evilSymlink), 10*1024*1024); err == nil {
		t.Fatal("expected zip symlink rejection, got nil")
	}
}
