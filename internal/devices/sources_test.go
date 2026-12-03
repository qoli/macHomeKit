package devices

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func writeSource(t *testing.T, dir, relative string, device DeviceDefinition) string {
	t.Helper()
	path := filepath.Join(dir, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(device)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDirectorySourcesPreserveIdentityAndNestedServiceOrder(t *testing.T) {
	dir := t.TempDir()
	_, fan := fanFixture()
	_, tv := televisionFixture()
	fan.Devices[0].Services = []ServiceDefinition{
		{ID: "second-in-sort", Name: "Primary additional switch", Type: "switch", Bindings: map[string]Binding{"value": {EntityRef: EntityRef{EntityID: "switch.lock"}}}},
		{ID: "first-in-sort", Name: "Another switch", Type: "switch", Bindings: map[string]Binding{"value": {EntityRef: EntityRef{EntityID: "switch.other"}}}},
	}
	path := writeSource(t, dir, "xiaomi/first-file.json", fan.Devices[0])
	writeSource(t, dir, "webos/last-file.json", tv.Devices[0])
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("**/*.json\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := Definition{SchemaVersion: Version, Devices: []DeviceDefinition{tv.Devices[0], fan.Devices[0]}}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("directory assembly changed a device, binding, service or input")
	}
	if err = os.Rename(path, filepath.Join(dir, "renamed-device.json")); err != nil {
		t.Fatal(err)
	}
	again, err := ReadDirectory(dir)
	if err != nil || !reflect.DeepEqual(again, want) || again.Revision() != got.Revision() {
		t.Fatalf("moving a source changed the logical definition: %v", err)
	}
}

func TestDirectorySourceErrorsNeverBecomePartialDefinitions(t *testing.T) {
	_, fixture := fanFixture()
	valid := fixture.Devices[0]
	for _, tc := range []struct {
		name, content, want string
	}{
		{"unknown field", `{"id":"fan","extra":true}`, `unknown field "extra"`},
		{"collection instead of device", `{"schema_version":1,"devices":[]}`, `unknown field "schema_version"`},
		{"trailing object", `{} {}`, "one device object"},
		{"invalid profile", `{"id":"bad","name":"Bad","profile":"missing","homekit":{"mode":"bridge"},"bindings":{}}`, "unsupported profile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeSource(t, dir, "good.json", valid)
			path := filepath.Join(dir, "invalid.json")
			if err := os.WriteFile(path, []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := ReadDirectory(dir)
			if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("lost original source error: %v", err)
			}
		})
	}
	t.Run("duplicate logical ID", func(t *testing.T) {
		dir := t.TempDir()
		first := writeSource(t, dir, "xiaomi/first.json", valid)
		second := writeSource(t, dir, "other/second.json", valid)
		_, err := ReadDirectory(dir)
		if err == nil || !strings.Contains(err.Error(), first) || !strings.Contains(err.Error(), second) || !strings.Contains(err.Error(), "duplicate device ID") {
			t.Fatalf("duplicate identity sources not identified: %v", err)
		}
	})
	t.Run("conflicting independent publisher ports", func(t *testing.T) {
		dir := t.TempDir()
		_, tv := televisionFixture()
		writeSource(t, dir, "first.json", tv.Devices[0])
		tv.Devices[0].ID = "another-tv"
		writeSource(t, dir, "second.json", tv.Devices[0])
		_, err := ReadDirectory(dir)
		if err == nil || !strings.Contains(err.Error(), "unique TCP port") {
			t.Fatalf("global publication conflict accepted: %v", err)
		}
	})
	t.Run("missing empty or file source", func(t *testing.T) {
		dir := t.TempDir()
		file := writeSource(t, dir, "device.json", valid)
		for _, path := range []string{filepath.Join(dir, "missing"), t.TempDir(), file} {
			if _, err := ReadDirectory(path); err == nil {
				t.Fatalf("invalid source became a deployable empty collection: %s", path)
			}
		}
	})
}

func TestDefinitionRevisionIgnoresDeviceOrderButKeepsServiceOrder(t *testing.T) {
	_, fan := fanFixture()
	_, tv := televisionFixture()
	fan.Devices[0].Services = []ServiceDefinition{{ID: "first"}, {ID: "second"}}
	d := Definition{SchemaVersion: Version, Devices: []DeviceDefinition{fan.Devices[0], tv.Devices[0]}}
	before := slices.Clone(d.Devices)
	revision := d.Revision()
	if !reflect.DeepEqual(d.Devices, before) {
		t.Fatal("revision mutated the maintained source order")
	}
	reversed := Definition{SchemaVersion: Version, Devices: []DeviceDefinition{tv.Devices[0], fan.Devices[0]}}
	if diff := d.Diff(reversed); diff.Changed || len(diff.Added)+len(diff.Modified)+len(diff.Removed) != 0 {
		t.Fatalf("collection ordering changed deployment: %+v", diff)
	}
	reversed.Devices[1].Services = []ServiceDefinition{{ID: "second"}, {ID: "first"}}
	if reversed.Revision() == revision {
		t.Fatal("service order was erased from the revision")
	}
}
