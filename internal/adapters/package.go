package adapters

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"macHomeKit/internal/devices"
	hostRuntime "macHomeKit/internal/runtime"
)

//go:embed python/host.py python/mac_homekit.py
var sdk embed.FS

type Manifest struct {
	SchemaVersion int      `json:"schema_version"`
	ID            string   `json:"id"`
	Entrypoint    string   `json:"entrypoint"`
	Requirements  string   `json:"requirements"`
	Files         []string `json:"files"`
	Executables   []string `json:"executables,omitempty"`
}
type Package struct {
	Manifest Manifest `json:"manifest"`
	Revision string   `json:"revision"`
	files    map[string][]byte
}
type Installed struct {
	Manifest    Manifest                  `json:"manifest"`
	Revision    string                    `json:"revision"`
	Description devices.NativeDescription `json:"description"`
}

func readJSON(data []byte, value any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(value); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("expected exactly one JSON object")
	}
	return nil
}
func Check(dir string) (Package, error) {
	return readPackage(dir, true)
}
func readPackage(dir string, bundledSDK bool) (Package, error) {
	p := Package{files: map[string][]byte{}}
	raw, err := os.ReadFile(filepath.Join(dir, "adapter.json"))
	if err != nil {
		return p, err
	}
	if err = readJSON(raw, &p.Manifest); err != nil {
		return p, fmt.Errorf("adapter.json: %w", err)
	}
	m := p.Manifest
	if m.SchemaVersion != 1 || !devices.ValidStoreKey(m.ID) {
		return p, fmt.Errorf("adapter.json needs schema_version 1 and an adapter id")
	}
	seen := map[string]bool{}
	for _, name := range m.Files {
		if !filepath.IsLocal(name) || filepath.Clean(name) != name || name == "adapter.json" || name == "host.py" || name == "mac_homekit.py" || name == "installed.json" || strings.Split(name, string(filepath.Separator))[0] == "venv" || seen[name] {
			return p, fmt.Errorf("invalid or duplicate package file %q", name)
		}
		seen[name] = true
		path := filepath.Join(dir, name)
		// Resolve parents as well, so a declared file cannot leave the package via a symlink.
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return p, err
		}
		root, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return p, err
		}
		rel, err := filepath.Rel(root, resolved)
		if err != nil || !filepath.IsLocal(rel) {
			return p, fmt.Errorf("package file %q leaves source directory", name)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return p, err
		}
		if !info.Mode().IsRegular() {
			return p, fmt.Errorf("package file %q is not regular", name)
		}
		p.files[name], err = os.ReadFile(resolved)
		if err != nil {
			return p, err
		}
	}
	if !seen[m.Entrypoint] || filepath.Ext(m.Entrypoint) != ".py" || !seen[m.Requirements] {
		return p, fmt.Errorf("entrypoint (.py) and requirements lock must be declared in files")
	}
	executables := map[string]bool{}
	for _, name := range m.Executables {
		if !seen[name] || executables[name] {
			return p, fmt.Errorf("executable %q must be a unique declared package file", name)
		}
		executables[name] = true
		if !bundledSDK {
			info, err := os.Stat(filepath.Join(dir, name))
			if err != nil {
				return p, err
			}
			if info.Mode().Perm()&0100 == 0 {
				return p, fmt.Errorf("installed executable %q is not executable by its owner", name)
			}
		}
	}
	p.files["adapter.json"], err = json.Marshal(m)
	if err != nil {
		return p, err
	}
	for _, name := range []string{"host.py", "mac_homekit.py"} {
		if bundledSDK {
			p.files[name], err = sdk.ReadFile("python/" + name)
		} else {
			p.files[name], err = os.ReadFile(filepath.Join(dir, name))
		}
		if err != nil {
			return p, err
		}
	}
	names := make([]string, 0, len(p.files))
	for name := range p.files {
		names = append(names, name)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		content := p.files[name]
		fmt.Fprintf(h, "%d:%s%d:", len(name), name, len(content))
		h.Write(content)
	}
	p.Revision = hex.EncodeToString(h.Sum(nil))
	return p, nil
}
func packageDir(data, id, revision string) string {
	return filepath.Join(data, "python-adapters", id, revision)
}
func Load(data string, ref devices.SourceReference) (Installed, error) {
	var installed Installed
	if err := ref.Validate(); err != nil {
		return installed, err
	}
	dir := packageDir(data, ref.Adapter, ref.Revision)
	raw, err := os.ReadFile(filepath.Join(dir, "installed.json"))
	if err != nil {
		return installed, fmt.Errorf("adapter %s revision %s is not installed: %w", ref.Adapter, ref.Revision, err)
	}
	if err = readJSON(raw, &installed); err != nil {
		return installed, err
	}
	p, err := readPackage(dir, false)
	if err != nil {
		return installed, err
	}
	if installed.Revision != ref.Revision || p.Revision != ref.Revision || !equalManifest(installed.Manifest, p.Manifest) {
		return installed, fmt.Errorf("installed adapter revision or files differ from approved package")
	}
	if err = devices.ValidateDescription(installed.Description); err != nil {
		return installed, err
	}
	return installed, nil
}
func equalManifest(a, b Manifest) bool {
	ar, _ := json.Marshal(a)
	br, _ := json.Marshal(b)
	return bytes.Equal(ar, br)
}

type Installer struct {
	Data   string
	Python string
	Env    []string
}

func (i Installer) Install(ctx context.Context, source string, out io.Writer) (Installed, error) {
	var installed Installed
	p, err := Check(source)
	if err != nil {
		return installed, err
	}
	dir := packageDir(i.Data, p.Manifest.ID, p.Revision)
	if _, err := os.Stat(filepath.Join(dir, "installed.json")); err == nil {
		return Load(i.Data, devices.SourceReference{Type: "python", Adapter: p.Manifest.ID, Revision: p.Revision, DeviceKey: "installation", ConfigRef: "installation"})
	} else if !os.IsNotExist(err) {
		return installed, err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return installed, err
	}
	for name, content := range p.files {
		path := filepath.Join(dir, name)
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return installed, err
		}
		if old, err := os.ReadFile(path); err == nil && !bytes.Equal(old, content) {
			return installed, fmt.Errorf("incomplete installation has different file %q", name)
		} else if err != nil && !os.IsNotExist(err) {
			return installed, err
		}
		mode := os.FileMode(0600)
		for _, executable := range p.Manifest.Executables {
			if name == executable {
				mode = 0700
				break
			}
		}
		if err = os.WriteFile(path, content, mode); err != nil {
			return installed, err
		}
		if err = os.Chmod(path, mode); err != nil {
			return installed, err
		}
	}
	python := i.Python
	if python == "" {
		python = filepath.Join(i.Data, "runtime", "python", "bin", "python3")
	}
	env := i.Env
	if env == nil {
		env = hostRuntime.NativeEnv()
	}
	run := func(program string, args ...string) error {
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Env = env
		cmd.Stdout = out
		cmd.Stderr = out
		return cmd.Run()
	}
	venv := filepath.Join(dir, "venv")
	if err = run(python, "-m", "venv", venv); err != nil {
		return installed, fmt.Errorf("create adapter venv: %w", err)
	}
	python = filepath.Join(venv, "bin", "python")
	if err = run(python, "-m", "pip", "install", "--disable-pip-version-check", "--require-hashes", "-r", filepath.Join(dir, p.Manifest.Requirements)); err != nil {
		return installed, fmt.Errorf("install locked adapter dependencies: %w", err)
	}
	if err = run(python, "-m", "pip", "check"); err != nil {
		return installed, fmt.Errorf("adapter dependency check: %w", err)
	}
	cmd := exec.CommandContext(ctx, python, "-u", filepath.Join(dir, "host.py"), "--entrypoint", filepath.Join(dir, p.Manifest.Entrypoint), "--describe")
	cmd.Env = env
	cmd.Dir = dir
	cmd.Stderr = out
	raw, err := cmd.Output()
	if err != nil {
		return installed, fmt.Errorf("describe adapter: %w", err)
	}
	var desc devices.NativeDescription
	if err = readJSON(raw, &desc); err != nil {
		return installed, fmt.Errorf("adapter description: %w", err)
	}
	if err = devices.ValidateDescription(desc); err != nil {
		return installed, err
	}
	installed = Installed{Manifest: p.Manifest, Revision: p.Revision, Description: desc}
	raw, err = json.MarshalIndent(installed, "", "  ")
	if err != nil {
		return installed, err
	}
	path := filepath.Join(dir, "installed.json")
	if err = os.WriteFile(path+".new", append(raw, '\n'), 0600); err != nil {
		return installed, err
	}
	if err = os.Rename(path+".new", path); err != nil {
		return installed, err
	}
	return installed, nil
}
