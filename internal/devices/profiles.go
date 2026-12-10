package devices

import (
	"fmt"
	"strings"
)

type source struct {
	entity   Entity
	registry RegistryEntity
}

func resolveIdentity(ref EntityRef, inv Inventory) (string, RegistryEntity, error) {
	var record RegistryEntity
	found := false
	for _, r := range inv.Registry.Entities {
		if ref.RegistryID != "" && r.ID == ref.RegistryID || ref.RegistryID == "" && r.EntityID == ref.EntityID {
			record = r
			found = true
			break
		}
	}
	if ref.RegistryID != "" && !found {
		return "", record, fmt.Errorf("registry entity %q is missing", ref.RegistryID)
	}
	if ref.UniqueID != "" && (!found || record.UniqueID != ref.UniqueID) {
		return "", record, fmt.Errorf("entity identity does not match expected unique_id for %q", ref.EntityID)
	}
	if ref.Platform != "" && (!found || record.Platform != ref.Platform) {
		return "", record, fmt.Errorf("entity platform does not match %q", ref.Platform)
	}
	id := ref.EntityID
	if found {
		id = record.EntityID
	}
	return id, record, nil
}

func resolve(ref EntityRef, inv Inventory) (source, error) {
	id, record, err := resolveIdentity(ref, inv)
	if err != nil {
		return source{}, err
	}
	for _, e := range inv.Entities {
		if e.ID == id {
			return source{e, record}, nil
		}
	}
	return source{}, fmt.Errorf("source entity %q has no HA state", id)
}

func compile(def DeviceDefinition, inv Inventory) (haDevice, error) {
	if def.Profile == "television.v1" {
		return compileTelevision(def, inv)
	}
	device := haDevice{definition: def}
	primary, _, _ := profileRoles(def.Profile)
	if primary == "" {
		return compileServices(device, inv)
	}
	main, err := resolve(def.Bindings[primary].EntityRef, inv)
	if err != nil {
		return device, err
	}
	if domain(main.entity.ID) != primary {
		return device, fmt.Errorf("%s binding requires domain %s", primary, primary)
	}
	id := main.entity.ID
	add := func(spec Capability, readID string, read func(Entity) (any, error), writeID string, write func(Entity, any) (Action, error)) error {
		if spec.Kind == "boolean" && spec.ValueLabels == nil {
			spec.ValueLabels = map[string]string{"true": "開啟", "false": "關閉"}
		}
		if write != nil {
			probe := any(false)
			switch spec.Kind {
			case "number":
				probe = float64(0)
			case "enum":
				probe = spec.Options[0]
			}
			a, err := write(main.entity, probe)
			if err != nil {
				return err
			}
			if !hasService(inv, a.Domain, a.Service) {
				return fmt.Errorf("HA action %s.%s is not registered", a.Domain, a.Service)
			}
			// A boolean's true and false actions both form its contract.
			if spec.Kind == "boolean" {
				a, _ = write(main.entity, true)
				if !hasService(inv, a.Domain, a.Service) {
					return fmt.Errorf("HA action %s.%s is not registered", a.Domain, a.Service)
				}
			}
		}
		device.capabilities = append(device.capabilities, haCapability{spec: spec, readID: readID, writeID: writeID, read: read, write: write})
		return nil
	}
	addPower := func() error {
		return add(Capability{ID: "power", Label: "電源", Kind: "boolean", Writable: true}, id, powerValue, id, onOff(id))
	}
	if err = addPower(); err != nil {
		return device, err
	}
	switch def.Profile {
	case "fan.v1":
		features := main.registry.SupportedFeatures
		if raw, ok := main.entity.Attributes["supported_features"].(float64); ok {
			features = int(raw)
		}
		requested := map[string]bool{}
		for _, feature := range def.Features {
			requested[feature] = true
		}
		if requested["speed"] {
			if features&1 == 0 {
				return device, fmt.Errorf("speed was requested but the HA fan does not advertise it")
			}
			spec := Capability{ID: "speed", Label: "風速", Kind: "number", Writable: true, Unit: "%", Min: ptr(0), Max: ptr(100)}
			if step, ok := main.entity.Attributes["percentage_step"].(float64); ok {
				spec.Step = ptr(step)
			}
			err = add(spec, id, attributeNumber("percentage"), id, parameterAction(id, "fan", "set_percentage", "percentage", nil))
			if err != nil {
				return device, err
			}
		}
		if requested["oscillation"] {
			if features&2 == 0 {
				return device, fmt.Errorf("oscillation was requested but the HA fan does not advertise it")
			}
			err = add(Capability{ID: "oscillation", Label: "水平擺風", Kind: "boolean", Writable: true}, id, attributeBoolean("oscillating"), id, parameterAction(id, "fan", "oscillate", "oscillating", nil))
			if err != nil {
				return device, err
			}
		}
	case "climate.v1":
		unit, ok := main.entity.Attributes["temperature_unit"].(string)
		if !ok || unit != "°C" && unit != "°F" {
			return device, fmt.Errorf("climate temperature_unit must be °C or °F")
		}
		min, e1 := numeric(main.entity.Attributes["min_temp"])
		max, e2 := numeric(main.entity.Attributes["max_temp"])
		if e1 != nil || e2 != nil || min > max {
			return device, fmt.Errorf("climate temperature range is missing or invalid")
		}
		min, max = celsius(min, unit), celsius(max, unit)
		dehumidifier := contains(def.Features, "dehumidifier")
		supportedModes := stringList(main.entity.Attributes["hvac_modes"])
		if dehumidifier && (!contains(supportedModes, "dry") || !contains(supportedModes, "off")) {
			return device, fmt.Errorf("dehumidifier requires HA dry and off modes")
		}
		var modes []string
		for _, v := range supportedModes {
			if _, ok := HVACMode[v]; ok || dehumidifier && v == "dry" {
				modes = append(modes, v)
			}
		}
		if len(modes) == 0 {
			return device, fmt.Errorf("no thermostat-compatible HVAC modes")
		}
		modeLabels := map[string]string{"off": "關閉", "heat": "暖氣", "cool": "冷氣", "auto": "自動", "heat_cool": "冷暖自動"}
		if dehumidifier {
			modeLabels["dry"] = "除濕"
		}
		err = add(Capability{ID: "mode", Label: "模式", Kind: "enum", Writable: true, Options: modes, ValueLabels: modeLabels}, id, func(e Entity) (any, error) {
			if !contains(modes, e.State) {
				return nil, fmt.Errorf("HVAC mode %q cannot be represented by climate.v1", e.State)
			}
			return e.State, nil
		}, id, parameterAction(id, "climate", "set_hvac_mode", "hvac_mode", nil))
		if err != nil {
			return device, err
		}
		spec := Capability{ID: "target_temperature", Label: "設定溫度", Kind: "number", Writable: true, Unit: "°C", Min: ptr(min), Max: ptr(max)}
		if step, ok := main.entity.Attributes["target_temp_step"].(float64); ok {
			if unit == "°F" {
				step *= 5.0 / 9
			}
			spec.Step = ptr(step)
		}
		err = add(spec, id, temperatureAttribute("temperature", unit), id, parameterAction(id, "climate", "set_temperature", "temperature", func(value any) any {
			v := value.(float64)
			if unit == "°F" {
				v = v*9/5 + 32
			}
			return v
		}))
		if err != nil {
			return device, err
		}
		if _, external := def.Bindings["temperature"]; !external {
			if err = add(Capability{ID: "temperature", Label: "目前溫度", Kind: "number", Unit: "°C"}, id, temperatureAttribute("current_temperature", unit), "", nil); err != nil {
				return device, err
			}
		}
		activities := []string{"off", "idle", "heating", "cooling"}
		activityLabels := map[string]string{"off": "關閉", "idle": "待機", "heating": "製熱中", "cooling": "製冷中"}
		if dehumidifier {
			activities = append(activities, "drying")
			activityLabels["drying"] = "除濕中"
		}
		if err = add(Capability{ID: "activity", Label: "運轉狀態", Kind: "enum", Options: activities, ValueLabels: activityLabels}, id, func(e Entity) (any, error) {
			v, ok := e.Attributes["hvac_action"].(string)
			if !ok {
				return nil, fmt.Errorf("hvac_action is not available")
			}
			if !contains(activities, v) {
				return nil, fmt.Errorf("unsupported hvac_action %q", v)
			}
			return v, nil
		}, "", nil); err != nil {
			return device, err
		}
		features := main.registry.SupportedFeatures
		if raw, ok := main.entity.Attributes["supported_features"].(float64); ok {
			features = int(raw)
		}
		if dehumidifier && features&4 != 0 { // HA ClimateEntityFeature.TARGET_HUMIDITY
			low, e1 := numeric(main.entity.Attributes["min_humidity"])
			high, e2 := numeric(main.entity.Attributes["max_humidity"])
			if e1 != nil || e2 != nil || low < 0 || high > 100 || low > high {
				return device, fmt.Errorf("climate target humidity range is missing or invalid")
			}
			spec := Capability{ID: "target_humidity", Label: "目標濕度", Kind: "number", Writable: true, Unit: "%", Min: ptr(low), Max: ptr(high), Step: ptr(1)} // HA set_humidity uses whole percentages.
			if step, ok := main.entity.Attributes["target_humidity_step"].(float64); ok {
				spec.Step = ptr(step)
			}
			if err = add(spec, id, attributeNumber("humidity"), id, parameterAction(id, "climate", "set_humidity", "humidity", nil)); err != nil {
				return device, err
			}
		}
	}
	for _, role := range []string{"temperature", "humidity", "controls_locked"} {
		binding, exists := def.Bindings[role]
		if !exists {
			continue
		}
		src, err := resolve(binding.EntityRef, inv)
		if err != nil {
			return device, fmt.Errorf("%s: %w", role, err)
		}
		readSource := src
		if binding.Read != nil {
			readSource, err = resolve(*binding.Read, inv)
			if err != nil {
				return device, err
			}
		}
		if role == "controls_locked" {
			if domain(src.entity.ID) != "switch" {
				return device, fmt.Errorf("controls_locked write source must be a switch")
			}
			if domain(readSource.entity.ID) != "switch" && domain(readSource.entity.ID) != "binary_sensor" {
				return device, fmt.Errorf("controls_locked read source must be a switch or binary_sensor")
			}
			err = add(Capability{ID: role, Label: "童鎖", Kind: "boolean", Writable: true}, readSource.entity.ID, powerValue, src.entity.ID, onOff(src.entity.ID))
		} else {
			unit := binding.Unit
			observedUnit, _ := src.entity.Attributes["unit_of_measurement"].(string)
			if observedUnit == "" {
				observedUnit = src.registry.Unit
			}
			if observedUnit == "" && strings.Contains(binding.Attribute, "temperature") {
				observedUnit, _ = src.entity.Attributes["temperature_unit"].(string)
			}
			if unit != "" && observedUnit != "" && unit != observedUnit {
				return device, fmt.Errorf("%s configured unit differs from HA", role)
			}
			if unit == "" {
				unit = observedUnit
			}
			reader := func(e Entity) (any, error) {
				if binding.Attribute != "" {
					return numeric(e.Attributes[binding.Attribute])
				}
				return numeric(e.State)
			}
			spec := Capability{ID: role, Label: "濕度", Kind: "number", Unit: "%", Min: ptr(0), Max: ptr(100)}
			if role == "temperature" {
				if unit != "°C" && unit != "°F" {
					return device, fmt.Errorf("temperature source requires °C or °F")
				}
				spec = Capability{ID: role, Label: "溫度", Kind: "number", Unit: "°C"}
				readNumber := reader
				reader = func(e Entity) (any, error) {
					v, err := readNumber(e)
					if err != nil {
						return nil, err
					}
					return celsius(v.(float64), unit), nil
				}
			} else if unit != "%" {
				return device, fmt.Errorf("humidity source requires %%")
			}
			err = add(spec, src.entity.ID, reader, "", nil)
		}
		if err != nil {
			return device, err
		}
	}
	return compileServices(device, inv)
}

var HVACMode = map[string]int{"off": 0, "heat": 1, "cool": 2, "auto": 3, "heat_cool": 3}
var HVACAction = map[string]int{"off": 0, "idle": 0, "heating": 1, "cooling": 2}

func hasService(inv Inventory, dom, name string) bool {
	for _, v := range inv.Services[dom] {
		if v == name {
			return true
		}
	}
	return false
}
func powerValue(e Entity) (any, error) {
	if domain(e.ID) == "climate" {
		return e.State != "off", nil
	}
	if e.State != "on" && e.State != "off" {
		return nil, fmt.Errorf("invalid power state %q", e.State)
	}
	return e.State == "on", nil
}
func attributeNumber(name string) func(Entity) (any, error) {
	return func(e Entity) (any, error) { return numeric(e.Attributes[name]) }
}
func attributeBoolean(name string) func(Entity) (any, error) {
	return func(e Entity) (any, error) {
		v, ok := e.Attributes[name].(bool)
		if !ok {
			return nil, fmt.Errorf("%s is not a boolean", name)
		}
		return v, nil
	}
}
func temperatureAttribute(name, unit string) func(Entity) (any, error) {
	return func(e Entity) (any, error) {
		v, err := numeric(e.Attributes[name])
		if err != nil {
			return nil, err
		}
		return celsius(v, unit), nil
	}
}
func celsius(v float64, unit string) float64 {
	if unit == "°F" {
		return (v - 32) * 5 / 9
	}
	return v
}
func onOff(id string) func(Entity, any) (Action, error) {
	return func(_ Entity, value any) (Action, error) {
		name := "turn_off"
		if value.(bool) {
			name = "turn_on"
		}
		return Action{Domain: domain(id), Service: name, Target: map[string]any{"entity_id": id}}, nil
	}
}
func parameterAction(id, dom, name, key string, convert func(any) any) func(Entity, any) (Action, error) {
	return func(_ Entity, value any) (Action, error) {
		if convert != nil {
			value = convert(value)
		}
		return Action{Domain: dom, Service: name, Data: map[string]any{key: value}, Target: map[string]any{"entity_id": id}}, nil
	}
}
func stringList(value any) []string {
	var result []string
	for _, v := range asList(value) {
		if s, ok := v.(string); ok {
			result = append(result, s)
		}
	}
	return result
}
func asList(value any) []any { v, _ := value.([]any); return v }
