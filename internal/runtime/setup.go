package runtime

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"macHomeKit/internal/devices"
)

const HAVersion = "2026.12.0"
const PythonURL = "https://github.com/astral-sh/python-build-standalone/releases/download/20261201/cpython-3.14.10%2B20261201-x86_64-apple-darwin-install_only_stripped.tar.gz"
const PythonSHA256 = "644e71fbc22f61118444e0efaa3a20ef1d427c4ebe345916acded7f02f44d8ad"

func DefaultDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		panic(err)
	}
	return filepath.Join(home, "Library", "Application Support", "macHomeKit")
}

func Setup(ctx context.Context, dir string, out io.Writer) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	archive := filepath.Join(dir, "python-runtime.tar.gz")
	fmt.Fprintln(out, "Downloading pinned Python 3.14.10 for macOS Intel")
	if err := download(ctx, PythonURL, archive, PythonSHA256); err != nil {
		return err
	}
	target := filepath.Join(dir, "runtime")
	if err := extract(archive, target); err != nil {
		return err
	}
	python := filepath.Join(target, "python", "bin", "python3")
	venv := filepath.Join(dir, "venv")
	if err := run(ctx, out, python, "-m", "venv", venv); err != nil {
		return err
	}
	if err := NativeTools(ctx, out); err != nil {
		return err
	}
	if err := run(ctx, out, filepath.Join(venv, "bin", "python"), "-m", "pip", "install", "--disable-pip-version-check", "homeassistant=="+HAVersion, "voluptuous==0.15.2", "voluptuous-serialize==2.7.0", "imageio-ffmpeg==0.6.0", "aiowebostv==2.0.1"); err != nil {
		return err
	}
	if err := installXiaomi(ctx, dir, out); err != nil {
		return err
	}
	definitionPath := filepath.Join(dir, "devices.json")
	if _, err := os.Stat(definitionPath); os.IsNotExist(err) {
		if err = devices.WriteDefinition(definitionPath, devices.Definition{SchemaVersion: devices.SchemaVersion, Devices: []devices.DeviceDefinition{}}); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return run(ctx, out, filepath.Join(venv, "bin", "python"), "-c", "import homeassistant.const; print('HA installed:', homeassistant.const.__version__)")
}

func NativeBuildDir() string {
	h, e := os.UserHomeDir()
	if e != nil {
		panic(e)
	}
	return filepath.Join(h, ".local", "share", "macHomeKit", "build-tools")
}

func NativeTools(ctx context.Context, out io.Writer) error {
	root := NativeBuildDir()
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	tools := []struct{ name, url, sha string }{
		{"rustc-1.100.1-x86_64-apple-darwin", "https://static.rust-lang.org/dist/2026-11-27/rustc-1.100.1-x86_64-apple-darwin.tar.gz", "22deb5e9172f6760d08f13ecb38e845dd37a4aaaccb4818c22b5a2ea795609d0"},
		{"rust-std-1.100.1-x86_64-apple-darwin", "https://static.rust-lang.org/dist/2026-11-27/rust-std-1.100.1-x86_64-apple-darwin.tar.gz", "fc1eb9cee40d8bd0a1752330f23ac6e57c250e9cedc6345b52eba0da3a655eac"},
		{"cargo-1.100.1-x86_64-apple-darwin", "https://static.rust-lang.org/dist/2026-11-27/cargo-1.100.1-x86_64-apple-darwin.tar.gz", "5ac3d039762ac3cddde7a672f5627af8b2208f14a8076c70cc71e0c41dc01f46"},
	}
	if _, err := os.Stat(filepath.Join(root, "rust", "bin", "cargo")); os.IsNotExist(err) {
		for _, t := range tools {
			archive := filepath.Join(root, t.name+".tar.gz")
			fmt.Fprintln(out, "Preparing native build tool:", t.name)
			if err = download(ctx, t.url, archive, t.sha); err != nil {
				return err
			}
			if err = extract(archive, root); err != nil {
				return err
			}
			if err = run(ctx, out, "/bin/sh", filepath.Join(root, t.name, "install.sh"), "--prefix="+filepath.Join(root, "rust"), "--disable-ldconfig"); err != nil {
				return err
			}
		}
	} else if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(root, "openssl", "lib", "libcrypto.a")); os.IsNotExist(err) {
		archive := filepath.Join(root, "openssl-3.5.10.tar.gz")
		if err = download(ctx, "https://github.com/openssl/openssl/releases/download/openssl-3.5.10/openssl-3.5.10.tar.gz", archive, "809c73022dfbda5dc7c6c6908cb838d59cbbace61c02f4e6b5cbf0b3c456ca03"); err != nil {
			return err
		}
		if err = extract(archive, root); err != nil {
			return err
		}
		for _, args := range [][]string{{"./Configure", "darwin64-x86_64-cc", "no-shared", "--prefix=" + filepath.Join(root, "openssl"), "--libdir=lib"}, {"make", "-j" + strconv.Itoa(runtime.NumCPU())}, {"make", "install_sw"}} {
			c := exec.CommandContext(ctx, args[0], args[1:]...)
			c.Dir = filepath.Join(root, "openssl-3.5.10")
			c.Stdout = out
			c.Stderr = out
			c.Env = nativeEnv()
			if err = c.Run(); err != nil {
				return err
			}
		}
	} else if err != nil {
		return err
	}
	return run(ctx, out, filepath.Join(root, "rust", "bin", "rustc"), "--version")
}

func nativeEnv() []string {
	r := NativeBuildDir()
	return append(os.Environ(), "PATH="+filepath.Join(r, "rust", "bin")+":"+os.Getenv("PATH"), "OPENSSL_DIR="+filepath.Join(r, "openssl"), "OPENSSL_STATIC=1", "MACOSX_DEPLOYMENT_TARGET=12.0", "CARGO_HOME="+filepath.Join(r, "cargo-cache"))
}

// NativeEnv is shared with the independent Python adapter installer.
func NativeEnv() []string { return nativeEnv() }

func installXiaomi(ctx context.Context, dir string, out io.Writer) error {
	archive := filepath.Join(dir, "xiaomi-v0.5.0.tar.gz")
	if err := download(ctx, "https://codeload.github.com/XiaoMi/ha_xiaomi_home/tar.gz/refs/tags/v0.5.0", archive, "ec28afff5c6a2c3705ec4efc5a75f758b71bb5721726a2cc2fed1a6230fba9ad"); err != nil {
		return err
	}
	source := filepath.Join(dir, "integration-source")
	if err := extract(archive, source); err != nil {
		return err
	}
	target := filepath.Join(dir, "ha", "custom_components", "xiaomi_home")
	if _, err := os.Stat(target); os.IsNotExist(err) {
		if err = os.CopyFS(target, os.DirFS(filepath.Join(source, "ha_xiaomi_home-0.5.0", "custom_components", "xiaomi_home"))); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return run(ctx, out, filepath.Join(dir, "venv", "bin", "python"), "-m", "pip", "install", "--disable-pip-version-check", "construct>=2.10.56", "paho-mqtt", "numpy", "cryptography", "psutil")
}

func run(ctx context.Context, out io.Writer, name string, args ...string) error {
	c := exec.CommandContext(ctx, name, args...)
	c.Env = nativeEnv()
	c.Stdout = out
	c.Stderr = out
	if err := c.Run(); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(name), err)
	}
	return nil
}

func download(ctx context.Context, url, path, digest string) error {
	if f, e := os.Open(path); e == nil {
		h := sha256.New()
		_, e = io.Copy(h, f)
		f.Close()
		if e != nil {
			return e
		}
		if hex.EncodeToString(h.Sum(nil)) != digest {
			return fmt.Errorf("cached archive checksum mismatch: %s", path)
		}
		return nil
	} else if !os.IsNotExist(e) {
		return e
	}
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return fmt.Errorf("download HTTP %d: %s", r.StatusCode, url)
	}
	f, err := os.OpenFile(path+".part", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(f, hash), r.Body)
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	got := hex.EncodeToString(hash.Sum(nil))
	if got != digest {
		return fmt.Errorf("runtime checksum mismatch: got %s", got)
	}
	return os.Rename(path+".part", path)
}

func extract(archive, dir string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		clean := filepath.Clean(h.Name)
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("unsafe archive path %q", h.Name)
		}
		path := filepath.Join(dir, clean)
		switch h.Typeflag {
		case tar.TypeXGlobalHeader, tar.TypeXHeader:
			continue
		case tar.TypeDir:
			if err = os.MkdirAll(path, os.FileMode(h.Mode)); err != nil {
				return err
			}
		case tar.TypeReg:
			if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return err
			}
			dst, e := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, os.FileMode(h.Mode))
			if e != nil {
				return e
			}
			_, e = io.Copy(dst, tr)
			ce := dst.Close()
			if e != nil {
				return e
			}
			if ce != nil {
				return ce
			}
		case tar.TypeSymlink:
			resolved := filepath.Clean(filepath.Join(filepath.Dir(clean), h.Linkname))
			if filepath.IsAbs(h.Linkname) || resolved == ".." || strings.HasPrefix(resolved, "../") {
				return fmt.Errorf("unsafe archive link %q", h.Name)
			}
			if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return err
			}
			if old, e := os.Readlink(path); e == nil && old == h.Linkname {
				continue
			}
			if err = os.Symlink(h.Linkname, path); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported archive entry type %d: %s", h.Typeflag, h.Name)
		}
	}
}
