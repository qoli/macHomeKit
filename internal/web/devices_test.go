package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"macHomeKit/internal/devices"
)

type deviceBackend struct {
	calls    []devices.Action
	notReady bool
}

func (b *deviceBackend) Ready() bool { return !b.notReady }
func (b *deviceBackend) Inventory(context.Context) (devices.Inventory, error) {
	return devices.Inventory{Entities: []devices.Entity{{ID: "switch.source", State: "off"}}, Services: map[string][]string{"switch": {"turn_on", "turn_off"}}}, nil
}
func (b *deviceBackend) Invoke(_ context.Context, a devices.Action) error {
	b.calls = append(b.calls, a)
	return nil
}

type testPublisher struct {
	running bool
	starts  int
	fail    error
}

func (p *testPublisher) Validate(*devices.Set) error { return nil }
func (p *testPublisher) Start(*devices.Set) error {
	p.starts++
	if p.fail != nil {
		return p.fail
	}
	p.running = true
	return nil
}
func (p *testPublisher) Stop() error            { p.running = false; return nil }
func (p *testPublisher) Status() map[string]any { return map[string]any{"running": p.running} }
func controllerFixture(t *testing.T) (*deviceController, *deviceBackend, *testPublisher, *http.ServeMux) {
	t.Helper()
	dir := t.TempDir()
	d := devices.Definition{SchemaVersion: 1, Devices: []devices.DeviceDefinition{{ID: "desk", Name: "Desk", Profile: "switch.v1", HomeKit: devices.Publication{Mode: "bridge"}, Bindings: map[string]devices.Binding{"switch": {EntityRef: devices.EntityRef{EntityID: "switch.source"}}}}}}
	if err := devices.WriteDefinition(filepath.Join(dir, "devices.json"), d); err != nil {
		t.Fatal(err)
	}
	b := &deviceBackend{}
	p := &testPublisher{}
	c, err := newDeviceController(dir, devices.New(b), p)
	if err != nil {
		t.Fatal(err)
	}
	c.initialize(context.Background())
	if c.lastError != "" {
		t.Fatal(c.lastError)
	}
	mux := http.NewServeMux()
	c.routes(mux, b)
	return c, b, p, mux
}
func requestJSON(mux http.Handler, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}
func TestDeviceHTTPControlsOnlyCapabilitiesAndKeepsObservations(t *testing.T) {
	_, backend, _, mux := controllerFixture(t)
	w := requestJSON(mux, "GET", "/api/v1/devices", "")
	if w.Code != 200 || strings.Contains(w.Body.String(), "switch.source") {
		t.Fatalf("public device response: %d %s", w.Code, w.Body.String())
	}
	w = requestJSON(mux, "POST", "/api/v1/devices/desk/commands", `{"capability":"power","value":true}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"accepted"`) || len(backend.calls) != 1 {
		t.Fatalf("command response: %d %s", w.Code, w.Body.String())
	}
	w = requestJSON(mux, "GET", "/api/v1/devices/desk", "")
	if !strings.Contains(w.Body.String(), `"value":false`) {
		t.Fatal("command changed observation")
	}
	for _, tc := range []struct {
		path, body string
		status     int
		code       string
	}{{"/api/v1/devices/missing/commands", `{"capability":"power","value":true}`, 404, "unknown_device"}, {"/api/v1/devices/desk/commands", `{"capability":"power","value":"true"}`, 400, "invalid_value"}, {"/api/v1/devices/desk/commands", `{"capability":"power","value":true,"service":"delete"}`, 400, "invalid_request"}} {
		w = requestJSON(mux, "POST", tc.path, tc.body)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) {
			t.Fatalf("error: %d %s", w.Code, w.Body.String())
		}
	}
	if len(backend.calls) != 1 {
		t.Fatal("invalid command reached HA")
	}
}

func TestHARestartRefreshesObservationsWithoutRestartingPublisher(t *testing.T) {
	c, b, p, _ := controllerFixture(t)
	c.runtime.Suspend()
	b.notReady = true
	snapshot, err := c.runtime.Get("desk")
	if err != nil {
		t.Fatal(err)
	}
	value, _ := snapshot.Capability("power")
	if value.Available {
		t.Fatal("HA stop retained observation")
	}
	b.notReady = false
	c.initialize(context.Background())
	if c.lastError != "" || p.starts != 1 || !p.running {
		t.Fatal("HA restart rebuilt publisher", p.starts, c.lastError)
	}
	snapshot, _ = c.runtime.Get("desk")
	value, _ = snapshot.Capability("power")
	if !value.Available || value.Value != false {
		t.Fatal("fresh HA inventory was not activated")
	}
}

func TestBootstrapPublishesApprovedContractBeforeHAReady(t *testing.T) {
	c, b, _, _ := controllerFixture(t)
	b.notReady = true
	p := &testPublisher{}
	restarted, err := newDeviceController(filepath.Dir(c.path), devices.New(b), p)
	if err != nil {
		t.Fatal(err)
	}
	if err = restarted.bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p.starts != 1 || !p.running {
		t.Fatal("publication waited for HA readiness")
	}
	snapshot, err := restarted.runtime.Get("desk")
	if err != nil {
		t.Fatal(err)
	}
	value, _ := snapshot.Capability("power")
	if value.Available || value.Value != nil || value.CanWrite {
		t.Fatal("bootstrap fabricated HA observations")
	}
	b.notReady = false
	restarted.initialize(context.Background())
	if restarted.lastError != "" || p.starts != 1 {
		t.Fatal("HA readiness restarted publisher", restarted.lastError)
	}
}

func TestUnchangedApplyRefreshesSuspendedSourceWithoutPublicationRestart(t *testing.T) {
	c, _, p, _ := controllerFixture(t)
	c.runtime.Suspend()
	before, err := os.Stat(c.path)
	if err != nil {
		t.Fatal(err)
	}
	result, err := c.apply(context.Background(), c.definition)
	if err != nil {
		t.Fatal(err)
	}
	if result.(map[string]any)["changed"] != false || p.starts != 1 {
		t.Fatal("unchanged refresh restarted publication")
	}
	after, err := os.Stat(c.path)
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("unchanged refresh rewrote definition")
	}
	snapshot, _ := c.runtime.Get("desk")
	value, _ := snapshot.Capability("power")
	if !value.Available {
		t.Fatal("explicit no-change apply did not resume fresh observations")
	}
}
func TestValidationAndFailedApplyPreserveDefinition(t *testing.T) {
	c, _, p, mux := controllerFixture(t)
	before, err := os.ReadFile(c.path)
	if err != nil {
		t.Fatal(err)
	}
	candidate := bytes.ReplaceAll(before, []byte(`"Desk"`), []byte(`"Desk renamed"`))
	w := requestJSON(mux, "POST", "/api/v1/configuration/validate", string(candidate))
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	after, _ := os.ReadFile(c.path)
	if !bytes.Equal(before, after) || p.starts != 1 || c.definition.Devices[0].Name != "Desk" {
		t.Fatal("validation changed active configuration")
	}
	invalid := bytes.ReplaceAll(candidate, []byte("switch.source"), []byte("switch.missing"))
	w = requestJSON(mux, "POST", "/api/v1/configuration/apply", string(invalid))
	if w.Code != 400 {
		t.Fatal(w.Body.String())
	}
	after, _ = os.ReadFile(c.path)
	if !bytes.Equal(before, after) || p.starts != 1 {
		t.Fatal("invalid apply changed configuration")
	}
	w = requestJSON(mux, "POST", "/api/v1/configuration/apply", string(candidate))
	if w.Code != 200 || p.starts != 2 {
		t.Fatalf("apply: %d %s", w.Code, w.Body.String())
	}
	w = requestJSON(mux, "POST", "/api/v1/configuration/apply", string(candidate))
	if w.Code != 200 || p.starts != 2 || !strings.Contains(w.Body.String(), `"changed":false`) {
		t.Fatal("unchanged apply restarted HomeKit")
	}
}
func TestPublicationFailureIsExplicitAndDoesNotRollBack(t *testing.T) {
	c, _, p, mux := controllerFixture(t)
	d := c.definition
	d.Devices[0].Name = "New name"
	raw, _ := json.Marshal(d)
	p.fail = errors.New("port is occupied")
	w := requestJSON(mux, "POST", "/api/v1/configuration/apply", string(raw))
	if w.Code != 500 || !strings.Contains(w.Body.String(), "publication_failed") || !strings.Contains(w.Body.String(), "port is occupied") {
		t.Fatalf("hidden failure: %d %s", w.Code, w.Body.String())
	}
	saved, err := devices.ReadDefinition(c.path)
	if err != nil || saved.Devices[0].Name != "New name" || p.running {
		t.Fatal("failure silently rolled back or resumed old publication")
	}
	list, err := c.runtime.List()
	if err != nil || list[0].Name != "New name" || c.lastError == "" {
		t.Fatal("saved and active definitions differ without explicit error")
	}
}

func TestReorderedDirectoryApplyDoesNotRewriteOrRestartPublication(t *testing.T) {
	c, backend, publisher, mux := controllerFixture(t)
	d := c.definition
	second := d.Devices[0]
	second.ID, second.Name = "second", "Second"
	d.Devices = append(d.Devices, second)
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if w := requestJSON(mux, "POST", "/api/v1/configuration/apply", string(raw)); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	before, err := os.ReadFile(c.path)
	if err != nil {
		t.Fatal(err)
	}
	starts := publisher.starts
	d.Devices[0], d.Devices[1] = d.Devices[1], d.Devices[0]
	raw, _ = json.Marshal(d)
	for _, action := range []string{"validate", "apply"} {
		w := requestJSON(mux, "POST", "/api/v1/configuration/"+action, string(raw))
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"changed":false`) {
			t.Fatalf("reordered %s changed deployment: %d %s", action, w.Code, w.Body.String())
		}
	}
	after, err := os.ReadFile(c.path)
	if err != nil || !bytes.Equal(before, after) || publisher.starts != starts || !publisher.running || len(backend.calls) != 0 {
		t.Fatal("directory reordering rewrote configuration, restarted publication or operated a device")
	}
}
func TestSSEStartsWithSnapshotAndCancels(t *testing.T) {
	_, _, _, mux := controllerFixture(t)
	server := httptest.NewServer(mux)
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", server.URL+"/api/v1/events", nil)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	buf := make([]byte, 4096)
	n, err := response.Body.Read(buf)
	if err != nil && err != io.EOF {
		t.Fatal(err)
	}
	if !strings.Contains(string(buf[:n]), "event: snapshot") || !strings.Contains(string(buf[:n]), `"id":"desk"`) {
		t.Fatalf("missing snapshot: %s", buf[:n])
	}
	cancel()
}
