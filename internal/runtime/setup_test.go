package runtime

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractUpstreamPAXArchive(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "upstream.tar.gz")
	f, e := os.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	if e = tw.WriteHeader(&tar.Header{Name: "pax_global_header", Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": "upstream release metadata"}}); e != nil {
		t.Fatal(e)
	}
	payload := []byte("native binary fixture")
	tw.WriteHeader(&tar.Header{Name: "python/bin/python3", Mode: 0755, Size: int64(len(payload))})
	tw.Write(payload)
	tw.Close()
	gz.Close()
	f.Close()
	dest := filepath.Join(dir, "runtime")
	if e = extract(path, dest); e != nil {
		t.Fatal(e)
	}
	actual, e := os.ReadFile(filepath.Join(dest, "python/bin/python3"))
	if e != nil {
		t.Fatal(e)
	}
	if string(actual) != string(payload) {
		t.Fatal("archive content changed")
	}
}

func TestDownloadReportsFailureWithoutRetry(t *testing.T) {
	requests := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests++; w.WriteHeader(503) }))
	defer s.Close()
	err := download(context.Background(), s.URL, filepath.Join(t.TempDir(), "archive"), "unused")
	if err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("original download failure missing: %v", err)
	}
	if requests != 1 {
		t.Fatalf("unexpected retry: %d requests", requests)
	}
}
