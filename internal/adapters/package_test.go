package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"macHomeKit/internal/devices"
)

func nativePackageFixture(t *testing.T) (string, Manifest) {
	t.Helper()
	dir := t.TempDir()
	manifest := Manifest{SchemaVersion: 1, ID: "native-fixture", Entrypoint: "adapter.py", Requirements: "requirements.lock",
		Files:       []string{"adapter.py", "requirements.lock", "Helper.app/Contents/MacOS/helper"},
		Executables: []string{"Helper.app/Contents/MacOS/helper"}}
	files := map[string]string{
		"adapter.py": `from mac_homekit import Adapter as BaseAdapter
class Adapter(BaseAdapter):
    @classmethod
    def describe(cls):
        return {'manufacturer': 'Fixture', 'capabilities': [{'id': 'power', 'label': 'Power', 'kind': 'boolean', 'writable': True}]}
`,
		"requirements.lock":                "",
		"Helper.app/Contents/MacOS/helper": "#!/bin/sh\nprintf 'native-helper\\n'\n",
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeManifest(t, dir, manifest)
	return dir, manifest
}

func writeManifest(t *testing.T, dir string, manifest Manifest) {
	t.Helper()
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "adapter.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestNativeExecutableInstallAndIntegrity(t *testing.T) {
	source, manifest := nativePackageFixture(t)
	python, err := exec.LookPath("python3.14")
	if err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	var diagnostic bytes.Buffer
	installed, err := (Installer{Data: data, Python: python}).Install(context.Background(), source, &diagnostic)
	if err != nil {
		t.Fatalf("install: %v\n%s", err, diagnostic.String())
	}
	dir := packageDir(data, installed.Manifest.ID, installed.Revision)
	helper := filepath.Join(dir, manifest.Executables[0])
	for name, want := range map[string]os.FileMode{"adapter.py": 0600, manifest.Executables[0]: 0700} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s: info=%v err=%v want mode=%o", name, info, err, want)
		}
	}
	output, err := exec.Command(helper).Output()
	if err != nil || string(output) != "native-helper\n" {
		t.Fatalf("installed native helper: output=%q error=%v", output, err)
	}
	ref := devices.SourceReference{Type: "python", Adapter: manifest.ID, Revision: installed.Revision, DeviceKey: "fixture", ConfigRef: "fixture"}
	if _, err := Load(data, ref); err != nil {
		t.Fatal(err)
	}
	manifest.Executables = nil
	writeManifest(t, source, manifest)
	changed, err := Check(source)
	if err != nil || changed.Revision == installed.Revision {
		t.Fatalf("executable declaration must participate in revision: err=%v", err)
	}
	if err := os.Chmod(helper, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(data, ref); err == nil {
		t.Fatal("loaded an installed helper without execute permission")
	}
}

func TestExecutableMustBeUniqueDeclaredFile(t *testing.T) {
	for _, names := range [][]string{{"undeclared"}, {"../outside"}, {"Helper.app/Contents/MacOS/helper", "Helper.app/Contents/MacOS/helper"}} {
		t.Run(names[0], func(t *testing.T) {
			dir, manifest := nativePackageFixture(t)
			manifest.Executables = names
			writeManifest(t, dir, manifest)
			if _, err := Check(dir); err == nil {
				t.Fatal("accepted invalid executable declaration")
			}
		})
	}
}
