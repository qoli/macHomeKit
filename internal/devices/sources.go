package devices

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ReadDirectory assembles per-device sources into a deployment definition.
// Git ignore rules affect publication of sources, never which devices are loaded.
// Only logical IDs determine identity; paths are organizational metadata.
func ReadDirectory(dir string) (Definition, error) {
	d := Definition{SchemaVersion: SchemaVersion, Devices: []DeviceDefinition{}}
	info, err := os.Stat(dir)
	if err != nil {
		return d, fmt.Errorf("read device sources %s: %w", dir, err)
	}
	if !info.IsDir() {
		return d, failure("invalid_definition", "%s: device source must be a directory", dir)
	}
	origins := map[string]string{}
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || filepath.Ext(path) != ".json" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var device DeviceDefinition
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err = decoder.Decode(&device); err != nil {
			return failure("invalid_definition", "%s: %v", path, err)
		}
		if err = decoder.Decode(new(any)); err != io.EOF {
			return failure("invalid_definition", "%s: must contain one device object", path)
		}
		if previous, exists := origins[device.ID]; exists {
			return failure("invalid_definition", "%s: duplicate device ID %q (also in %s)", path, device.ID, previous)
		}
		if err = (Definition{SchemaVersion: SchemaVersion, Devices: []DeviceDefinition{device}}).Validate(); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		origins[device.ID] = path
		d.Devices = append(d.Devices, device)
		return nil
	})
	if err != nil {
		return d, fmt.Errorf("read device sources: %w", err)
	}
	if len(d.Devices) == 0 {
		return d, failure("invalid_definition", "%s: no device JSON sources found; an empty source directory is not an explicit empty definition", dir)
	}
	slices.SortFunc(d.Devices, func(a, b DeviceDefinition) int { return strings.Compare(a.ID, b.ID) })
	return d, d.Validate()
}
