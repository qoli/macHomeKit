package devices

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

func Parse(data []byte) (Definition, error) {
	var d Definition
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&d); err != nil {
		return d, failure("invalid_definition", "devices.json: %v", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return d, failure("invalid_definition", "devices.json must contain one JSON object")
	}
	return d, d.Validate()
}

func (d Definition) Validate() error {
	if d.SchemaVersion != SchemaVersion {
		return failure("invalid_definition", "unsupported schema_version %d", d.SchemaVersion)
	}
	if d.Devices == nil {
		return failure("invalid_definition", "devices must be an array (use [] for an intentionally empty definition)")
	}
	ids := make(map[string]bool)
	ports := map[int]bool{51826: true}
	for _, dev := range d.Devices {
		if dev.ID == "" || dev.Name == "" || ids[dev.ID] {
			return failure("invalid_definition", "device IDs and names are required; IDs must be unique: %q", dev.ID)
		}
		ids[dev.ID] = true
		if dev.HomeKit.Mode != "bridge" && dev.HomeKit.Mode != "none" && dev.HomeKit.Mode != "accessory" {
			return failure("invalid_definition", "%s: unsupported homekit.mode", dev.ID)
		}
		if dev.HomeKit.Mode == "accessory" {
			if dev.Profile != "television.v1" || dev.HomeKit.Port < 1 || dev.HomeKit.Port > 65535 || ports[dev.HomeKit.Port] {
				return failure("invalid_definition", "%s: television accessory needs a unique TCP port (bridge uses 51826)", dev.ID)
			}
			ports[dev.HomeKit.Port] = true
		} else if dev.HomeKit.Port != 0 {
			return failure("invalid_definition", "%s: port applies only to accessory publication", dev.ID)
		}
		if dev.Profile == "television.v1" && dev.HomeKit.Mode == "bridge" {
			return failure("invalid_definition", "%s: HomeKit televisions require accessory mode", dev.ID)
		}
		if err := validateTelevision(dev); err != nil {
			return failure("invalid_definition", "%s: %v", dev.ID, err)
		}
		primary, roles, ok := profileRoles(dev.Profile)
		if !ok {
			return failure("invalid_definition", "%s: unsupported profile %q", dev.ID, dev.Profile)
		}
		features := map[string]bool{}
		for _, feature := range dev.Features {
			valid := dev.Profile == "fan.v1" && (feature == "speed" || feature == "oscillation") || dev.Profile == "air_purifier.v1" && (feature == "speed" || feature == "automatic") || dev.Profile == "climate.v1" && feature == "dehumidifier" || dev.Profile == "television.v1" && televisionFeatures[feature]
			if !valid || features[feature] {
				return failure("invalid_definition", "%s: unsupported or duplicate feature %q", dev.ID, feature)
			}
			features[feature] = true
		}
		if features["dehumidifier"] {
			if _, ok := dev.Bindings["humidity"]; !ok {
				return failure("invalid_definition", "%s: dehumidifier requires an observed humidity binding", dev.ID)
			}
		}
		if dev.Source != nil {
			if err := validatePythonDefinition(dev); err != nil {
				return failure("invalid_definition", "%s: %v", dev.ID, err)
			}
			continue
		}
		if dev.Profile == "air_purifier.v1" {
			return failure("invalid_definition", "%s: air_purifier.v1 requires a Python source", dev.ID)
		}
		if _, ok := dev.Bindings[primary]; primary != "" && !ok {
			return failure("invalid_definition", "%s: binding %q is required", dev.ID, primary)
		}
		for role, binding := range dev.Bindings {
			if binding.Capability != "" {
				return failure("invalid_definition", "%s: capability bindings require a Python source", dev.ID)
			}
			if !roles[role] {
				return failure("invalid_definition", "%s: unknown binding role %q", dev.ID, role)
			}
			if binding.EntityID == "" && binding.RegistryID == "" {
				return failure("invalid_definition", "%s/%s: entity_id or registry_id is required", dev.ID, role)
			}
			if binding.Read != nil && (role != "controls_locked" || binding.Read.EntityID == "" && binding.Read.RegistryID == "") {
				return failure("invalid_definition", "%s/%s: a read override is supported only for controls_locked and must identify an entity", dev.ID, role)
			}
			if (binding.Attribute != "" || binding.Unit != "") && role != "temperature" && role != "humidity" {
				return failure("invalid_definition", "%s/%s: attribute and unit apply to sensor bindings", dev.ID, role)
			}
		}
		if err := validateServices(dev); err != nil {
			return failure("invalid_definition", "%s: %v", dev.ID, err)
		}
		for _, entity := range dev.Unmapped {
			if entity.Reason == "" || entity.EntityID == "" && entity.RegistryID == "" {
				return failure("invalid_definition", "%s: unmapped entries need a source and reason", dev.ID)
			}
		}
	}
	return nil
}

func profileRoles(profile string) (string, map[string]bool, bool) {
	switch profile {
	case "air_purifier.v1":
		return "", map[string]bool{}, true
	case "fan.v1":
		return "fan", map[string]bool{"fan": true, "temperature": true, "humidity": true, "controls_locked": true}, true
	case "climate.v1":
		return "climate", map[string]bool{"climate": true, "temperature": true, "humidity": true}, true
	case "switch.v1":
		return "switch", map[string]bool{"switch": true}, true
	case "accessory.v1":
		return "", map[string]bool{}, true
	case "television.v1":
		return "media_player", map[string]bool{"media_player": true}, true
	}
	return "", nil, false
}

func (d Definition) Revision() string {
	// Directory layout and collection order do not change a logical definition.
	// Keep service/input order intact: it can determine the primary HAP service.
	d.Devices = slices.Clone(d.Devices)
	slices.SortFunc(d.Devices, func(a, b DeviceDefinition) int { return strings.Compare(a.ID, b.ID) })
	data, _ := json.Marshal(d)
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func ReadDefinition(path string) (Definition, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Definition{}, fmt.Errorf("read device definition: %w", err)
	}
	return Parse(data)
}

func WriteDefinition(path string, d Definition) error {
	if err := d.Validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	if err = os.WriteFile(path+".new", append(data, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}
