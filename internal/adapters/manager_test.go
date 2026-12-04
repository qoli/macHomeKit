package adapters

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"macHomeKit/internal/devices"
)

func fixtureWheel(t *testing.T, dir string) string {
	t.Helper()
	var raw bytes.Buffer
	w := zip.NewWriter(&raw)
	for name, content := range map[string]string{
		"agent_fixture_dependency/__init__.py":              "LABEL = 'Dependency imported'\n",
		"agent_fixture_dependency-1.0.0.dist-info/METADATA": "Metadata-Version: 2.1\nName: agent-fixture-dependency\nVersion: 1.0.0\n",
		"agent_fixture_dependency-1.0.0.dist-info/WHEEL":    "Wheel-Version: 1.0\nGenerator: macHomeKit-test\nRoot-Is-Purelib: true\nTag: py3-none-any\n",
		"agent_fixture_dependency-1.0.0.dist-info/RECORD":   "",
	} {
		file, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(file, content)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "agent_fixture_dependency-1.0.0-py3-none-any.whl")
	if err := os.WriteFile(path, raw.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("--no-index\n--find-links %s\nagent-fixture-dependency==1.0.0 --hash=sha256:%x\n", dir, sha256.Sum256(raw.Bytes()))
}

const httpFixture = `import asyncio
import json
import os
import urllib.request
from agent_fixture_dependency import LABEL
from mac_homekit import Adapter as BaseAdapter

class Adapter(BaseAdapter):
    @classmethod
    def describe(cls):
        return {'manufacturer': 'Fixture', 'capabilities': [
            {'id': 'relay', 'label': LABEL, 'kind': 'boolean', 'writable': True},
            {'id': 'click', 'label': 'Click', 'kind': 'event', 'writable': False}]}
    async def start(self, context):
        print('adapter diagnostic on stderr')
        self.context = context
        self.context.task(self.observe())
    async def observe(self):
        while True:
            def read():
                with urllib.request.urlopen(self.context.config['url']) as response:
                    return json.load(response)['power']
            self.context.observe('relay', await asyncio.to_thread(read))
            await asyncio.sleep(self.context.config['poll_interval'])
    async def execute(self, capability, value):
        if self.context.config.get('crash'):
            os._exit(7)
        for _ in range(self.context.config.get('events', 0)):
            self.context.event('click', 0)
        def write():
            request = urllib.request.Request(self.context.config['url'], data=json.dumps({'power': value}).encode(), method='POST')
            with urllib.request.urlopen(request) as response:
                response.read()
        await asyncio.to_thread(write)
`

func testInstall(t *testing.T) (string, Installed) {
	t.Helper()
	python, err := exec.LookPath("python3.14")
	if err != nil {
		t.Fatal("Python 3.14 is required for adapter integration tests:", err)
	}
	source := t.TempDir()
	data := t.TempDir()
	manifest := Manifest{SchemaVersion: 1, ID: "fixture", Entrypoint: "adapter.py", Requirements: "requirements.lock", Files: []string{"adapter.py", "requirements.lock"}}
	raw, _ := json.Marshal(manifest)
	for name, content := range map[string][]byte{"adapter.json": raw, "adapter.py": []byte(httpFixture), "requirements.lock": []byte(fixtureWheel(t, source))} {
		if err = os.WriteFile(filepath.Join(source, name), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var diagnostic bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	installed, err := (Installer{Data: data, Python: python, Env: append(os.Environ(), "PIP_CONFIG_FILE="+os.DevNull, "PYTHONNOUSERSITE=1")}).Install(ctx, source, &diagnostic)
	if err != nil {
		t.Fatalf("install: %v\n%s", err, diagnostic.String())
	}
	if installed.Description.Capabilities[0].Label != "Dependency imported" {
		t.Fatal("package dependency was not imported")
	}
	if _, err = os.Stat(filepath.Join(data, "venv")); !os.IsNotExist(err) {
		t.Fatal("adapter installation touched HA venv")
	}
	return data, installed
}
func await(t *testing.T, changed <-chan struct{}, predicate func() bool) {
	t.Helper()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for !predicate() {
		select {
		case <-changed:
		case <-deadline.C:
			t.Fatal("timed out waiting for observed worker state")
		}
	}
}
func TestInstalledPythonWorkerControlsHTTPDeviceWithoutHA(t *testing.T) {
	data, installed := testInstall(t)
	var mu sync.Mutex
	physical := false
	writes := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == "POST" {
			writes++
			w.Write([]byte(`{}`))
			return
		}
		json.NewEncoder(w).Encode(map[string]bool{"power": physical})
	}))
	defer server.Close()
	configDir := filepath.Join(data, "adapter-config")
	os.MkdirAll(configDir, 0700)
	config, _ := json.Marshal(map[string]any{"url": server.URL, "poll_interval": 0.01, "events": 100})
	if err := os.WriteFile(filepath.Join(configDir, "fixture.json"), config, 0600); err != nil {
		t.Fatal(err)
	}
	ref := devices.SourceReference{Type: "python", Adapter: installed.Manifest.ID, Revision: installed.Revision, DeviceKey: "physical-device", ConfigRef: "fixture"}
	definition := devices.Definition{SchemaVersion: devices.SchemaVersion, Devices: []devices.DeviceDefinition{{ID: "native", Name: "Native", Profile: "switch.v1", HomeKit: devices.Publication{Mode: "bridge"}, Source: &ref, Bindings: map[string]devices.Binding{"power": {Capability: "relay"}}, Services: []devices.ServiceDefinition{{ID: "button", Name: "Button", Type: "stateless_switch", Bindings: map[string]devices.Binding{"single": {Capability: "click"}}}}}}}
	m := NewManager(data)
	r := devices.New(nil)
	r.RegisterSource("python", &devices.PythonSource{Backend: m})
	changed, cancel := r.Subscribe()
	defer cancel()
	set, err := r.Prepare(context.Background(), definition)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Status()) != 0 {
		t.Fatal("validation launched a worker")
	}
	r.Activate(set)
	if err = r.StartSources(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := m.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	observed := func() devices.Value {
		snapshot, err := r.Get("native")
		if err != nil {
			t.Fatal(err)
		}
		value, _ := snapshot.Capability("power")
		return value
	}
	await(t, changed, func() bool { return observed().Available })
	if observed().Value != false {
		t.Fatal("real false reading lost")
	}
	events, unsubscribe := set.SubscribeEvents()
	defer unsubscribe()
	if _, err = r.Execute(context.Background(), "native", devices.Command{Capability: "power", Value: true}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	count := writes
	mu.Unlock()
	if count != 1 || observed().Value != false {
		t.Fatal("command replayed or fabricated a physical observation")
	}
	for i := 0; i < 100; i++ {
		select {
		case event := <-events:
			if event.Capability != "button.single" || event.Value != 0 {
				t.Fatal(event)
			}
		case <-time.After(time.Second):
			t.Fatal("lost event", i)
		}
	}
	mu.Lock()
	physical = true
	mu.Unlock()
	await(t, changed, func() bool { return observed().Value == true })
	r.Suspend()
	if !observed().Available {
		t.Fatal("HA stop disabled Python worker")
	}
	pid := m.Status()[0].PID
	if err = r.StartSources(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.Status()[0].PID != pid {
		t.Fatal("unchanged reconciliation restarted worker")
	}
	if err = m.Restart(context.Background(), "native"); err != nil {
		t.Fatal(err)
	}
	await(t, changed, func() bool { return observed().Available && m.Status()[0].PID != pid })
	select {
	case e := <-events:
		t.Fatal("restart replayed historic event", e)
	default:
	}
	if err = os.WriteFile(filepath.Join(configDir, "fixture.json"), []byte(fmt.Sprintf(`{"url":%q,"poll_interval":0.01,"crash":true}`, server.URL)), 0600); err != nil {
		t.Fatal(err)
	}
	if err = m.Restart(context.Background(), "native"); err != nil {
		t.Fatal(err)
	}
	await(t, changed, func() bool { return observed().Available })
	if _, err = r.Execute(context.Background(), "native", devices.Command{Capability: "power", Value: false}); err == nil {
		t.Fatal("worker exit acknowledged a command")
	}
	await(t, changed, func() bool { return m.Status()[0].State == "fatal" })
	if observed().Available || observed().Value != nil || !strings.Contains(m.Status()[0].Error, "exit status 7") {
		t.Fatal("worker failure hidden", m.Status())
	}
	if err = r.StartSources(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.Status()[0].State != "fatal" {
		t.Fatal("failed worker automatically restarted")
	}
}

func TestPackageRejectsChangedInstalledCodeAndEscapingFiles(t *testing.T) {
	data, installed := testInstall(t)
	ref := devices.SourceReference{Type: "python", Adapter: installed.Manifest.ID, Revision: installed.Revision, DeviceKey: "device", ConfigRef: "config"}
	dir := packageDir(data, ref.Adapter, ref.Revision)
	if err := os.WriteFile(filepath.Join(dir, "adapter.py"), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(data, ref); err == nil {
		t.Fatal("loaded modified code under an approved revision")
	}
	source := t.TempDir()
	outside := filepath.Join(t.TempDir(), "private.py")
	os.WriteFile(outside, []byte("secret"), 0600)
	os.Symlink(outside, filepath.Join(source, "adapter.py"))
	raw, _ := json.Marshal(Manifest{SchemaVersion: 1, ID: "escape", Entrypoint: "adapter.py", Requirements: "requirements.lock", Files: []string{"adapter.py", "requirements.lock"}})
	os.WriteFile(filepath.Join(source, "adapter.json"), raw, 0600)
	os.WriteFile(filepath.Join(source, "requirements.lock"), nil, 0600)
	if _, err := Check(source); err == nil {
		t.Fatal("package included a file outside its source directory")
	}
}
