package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAdapterCLIValidationDoesNotExecuteCodeOrInstall(t *testing.T) {
	dir := t.TempDir()
	manifest := `{"schema_version":1,"id":"example","entrypoint":"adapter.py","requirements":"requirements.lock","files":["adapter.py","requirements.lock"]}`
	for name, content := range map[string]string{"adapter.json": manifest, "adapter.py": "raise RuntimeError('must not execute during static validation')\n", "requirements.lock": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out, diagnostic bytes.Buffer
	if err := adapterCommand(context.Background(), []string{"validate", "--dir", dir}, &out, &diagnostic); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Revision string `json:"revision"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || len(result.Revision) != 64 {
		t.Fatal("missing immutable revision", out.String(), err)
	}
	if _, err := os.Stat(filepath.Join(dir, "venv")); !os.IsNotExist(err) {
		t.Fatal("validation installed dependencies")
	}
}
func TestAdapterCLIStatusAndExplicitRestartUseAgentEndpoints(t *testing.T) {
	requests := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		w.Write([]byte(`[]`))
	}))
	defer server.Close()
	for _, args := range [][]string{{"status", "--server", server.URL}, {"restart", "--device", "pc", "--server", server.URL}} {
		var out, diagnostic bytes.Buffer
		if err := adapterCommand(context.Background(), args, &out, &diagnostic); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(requests, ";") != "GET /api/v1/adapters;POST /api/v1/adapters/pc/restart" {
		t.Fatal(requests)
	}
}
