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

	"macHomeKit/internal/devices"
)

func TestAgentCLIValidationUsesRunningRuntimeOnce(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.URL.Path != "/api/v1/configuration/validate" {
			t.Errorf("wrong request %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(400)
		w.Write([]byte(`{"error":{"code":"invalid_definition","message":"registry identity mismatch"}}`))
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "devices.json")
	os.WriteFile(path, []byte(`{"schema_version":1,"devices":[]}`), 0600)
	var out bytes.Buffer
	err := deviceCommand(context.Background(), []string{"validate", "--server", server.URL, "--file", path}, &out)
	if err == nil || !strings.Contains(err.Error(), "registry identity mismatch") || calls != 1 || out.Len() != 0 {
		t.Fatalf("error hidden, retried or returned as success: %v calls=%d output=%s", err, calls, out.String())
	}
}

func TestAgentCLIDirectorySourcesUseExistingValidationAndApply(t *testing.T) {
	dir := t.TempDir()
	write := func(id, relative string) {
		t.Helper()
		path := filepath.Join(dir, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		device := devices.DeviceDefinition{ID: id, Name: id, Profile: "switch.v1", HomeKit: devices.Publication{Mode: "bridge"}, Bindings: map[string]devices.Binding{"switch": {EntityRef: devices.EntityRef{RegistryID: id + "-registry", UniqueID: id + "-unique", Platform: "example"}}}}
		raw, err := json.Marshal(device)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("z-device", "first.json")
	write("a-device", "nested/last.json")
	requests := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.Path)
		var got devices.Definition
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		if r.Method != "POST" || got.SchemaVersion != 1 || len(got.Devices) != 2 || got.Devices[0].ID != "a-device" || got.Devices[1].Bindings["switch"].RegistryID != "z-device-registry" {
			t.Errorf("directory assembly lost identity or changed protocol: %+v", got)
		}
		w.Write([]byte(`{"valid":true}`))
	}))
	defer server.Close()
	for _, action := range []string{"validate", "apply"} {
		var out bytes.Buffer
		if err := deviceCommand(context.Background(), []string{action, "--dir", dir, "--server", server.URL}, &out); err != nil {
			t.Fatal(err)
		}
	}
	if len(requests) != 2 || requests[0] != "/api/v1/configuration/validate" || requests[1] != "/api/v1/configuration/apply" {
		t.Fatalf("unexpected requests or automatic apply: %v", requests)
	}
	if _, err := os.Stat(filepath.Join(dir, "devices.json")); !os.IsNotExist(err) {
		t.Fatal("CLI wrote a generated collection into the maintained sources")
	}
}

func TestAgentCLIInvalidSourceNeverReachesServer(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer server.Close()
	dir := t.TempDir()
	for _, sourceArgs := range [][]string{nil, {"--dir", dir}, {"--dir", filepath.Join(dir, "missing")}, {"--dir", dir, "--file", "unused.json"}} {
		var out bytes.Buffer
		args := append([]string{"apply", "--server", server.URL}, sourceArgs...)
		if err := deviceCommand(context.Background(), args, &out); err == nil || out.Len() != 0 {
			t.Fatalf("invalid directory reported success: %v", err)
		}
	}
	if calls != 0 {
		t.Fatal("invalid or ambiguous sources reached the running installation")
	}
}
