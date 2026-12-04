package devices

import (
	"fmt"
	"math"
)

var serviceRoles = map[string][]string{
	"switch": {"value"}, "outlet": {"value", "in_use"}, "light": {"value"},
	"temperature": {"value"}, "humidity": {"value"}, "battery": {"value"},
	"motion": {"value"}, "button": {"value"}, "select": {"value"}, "select_action": {"value"},
	"stateless_switch": {"single", "double", "long"},
}

func validateServices(d DeviceDefinition) error {
	if d.Profile == "accessory.v1" && len(d.Services) == 0 {
		return fmt.Errorf("accessory.v1 requires services")
	}
	seen := map[string]bool{}
	for _, s := range d.Services {
		roles, ok := serviceRoles[s.Type]
		if !ok || s.ID == "" || s.Name == "" || seen[s.ID] {
			return fmt.Errorf("invalid or duplicate service %q (%s)", s.ID, s.Type)
		}
		seen[s.ID] = true
		if len(s.Bindings) == 0 {
			return fmt.Errorf("%s requires bindings", s.ID)
		}
		if s.Type != "stateless_switch" {
			if _, ok := s.Bindings["value"]; !ok {
				return fmt.Errorf("%s requires value binding", s.ID)
			}
		}
		if s.Type == "outlet" {
			if _, ok := s.Bindings["in_use"]; !ok {
				return fmt.Errorf("%s: outlet requires an actual power sensor for in_use", s.ID)
			}
		}
		for role, b := range s.Bindings {
			valid := false
			for _, v := range roles {
				valid = valid || v == role
			}
			if !valid || b.EntityID == "" && b.RegistryID == "" || b.Read != nil || b.Capability != "" {
				return fmt.Errorf("%s: invalid binding %s", s.ID, role)
			}
			if b.Attribute != "" {
				return fmt.Errorf("%s: this service binds the entity state directly", s.ID)
			}
			if b.Unit != "" && s.Type != "temperature" && s.Type != "humidity" && s.Type != "battery" {
				return fmt.Errorf("%s: unit is not supported", s.ID)
			}
		}
		features := map[string]bool{}
		for _, f := range s.Features {
			if s.Type != "light" || f != "brightness" && f != "color" && f != "color_temperature" || features[f] {
				return fmt.Errorf("%s: invalid feature %s", s.ID, f)
			}
			features[f] = true
		}
		if features["color"] && features["color_temperature"] {
			return fmt.Errorf("%s: choose RGB or color_temperature; HA does not supply a current color temperature in RGB mode", s.ID)
		}
		if s.Type == "battery" {
			if s.LowBatteryThreshold == nil || *s.LowBatteryThreshold < 0 || *s.LowBatteryThreshold > 100 {
				return fmt.Errorf("%s: explicit battery threshold in 0..100 is required", s.ID)
			}
		} else if s.LowBatteryThreshold != nil {
			return fmt.Errorf("%s: battery threshold applies only to battery", s.ID)
		}
	}
	return nil
}

func compileServices(d haDevice, inv Inventory) (haDevice, error) {
	for _, s := range d.definition.Services {
		desc := ServiceDescriptor{ID: s.ID, Name: s.Name, Type: s.Type, Capabilities: map[string]string{}}
		sources := map[string]source{}
		for role, b := range s.Bindings {
			src, err := resolve(b.EntityRef, inv)
			if err != nil {
				return d, fmt.Errorf("%s/%s: %w", s.ID, role, err)
			}
			sources[role] = src
		}
		src := sources["value"]
		id := src.entity.ID
		add := func(role string, spec Capability, reader func(Entity) (any, error), writer func(Entity, any) (Action, error), services ...string) error {
			spec.ID = s.ID + "." + role
			spec.Label = s.Name + " · " + spec.Label
			spec.Writable = writer != nil
			if spec.Kind == "boolean" && spec.ValueLabels == nil {
				spec.ValueLabels = map[string]string{"true": "開啟", "false": "關閉"}
			}
			for _, name := range services {
				if !hasService(inv, domain(id), name) {
					return fmt.Errorf("%s: HA action %s.%s is not registered", s.ID, domain(id), name)
				}
			}
			writeID := ""
			if writer != nil {
				writeID = id
			}
			d.capabilities = append(d.capabilities, haCapability{spec: spec, readID: id, writeID: writeID, read: reader, write: writer})
			desc.Capabilities[role] = spec.ID
			return nil
		}
		requireDomain := func(want string) error {
			if domain(id) != want {
				return fmt.Errorf("%s requires %s source", s.ID, want)
			}
			return nil
		}
		numberState := func(e Entity) (any, error) { return numeric(e.State) }
		switch s.Type {
		case "switch", "outlet":
			if err := requireDomain("switch"); err != nil {
				return d, err
			}
			if err := add("power", Capability{Label: "開關", Kind: "boolean"}, powerValue, onOff(id), "turn_on", "turn_off"); err != nil {
				return d, err
			}
			if s.Type == "outlet" {
				meter := sources["in_use"]
				if domain(meter.entity.ID) != "sensor" || meter.entity.Attributes["unit_of_measurement"] != "W" {
					return d, fmt.Errorf("%s: outlet in_use requires a watt sensor", s.ID)
				}
				spec := Capability{ID: s.ID + ".in_use", Label: s.Name + " · 負載使用中", Kind: "boolean", ValueLabels: map[string]string{"true": "有負載", "false": "無負載"}}
				d.capabilities = append(d.capabilities, haCapability{spec: spec, readID: meter.entity.ID, read: func(e Entity) (any, error) {
					n, err := numeric(e.State)
					if err != nil {
						return nil, err
					}
					return n > 0, nil
				}})
				desc.Capabilities["in_use"] = spec.ID
			}
		case "light":
			if err := requireDomain("light"); err != nil {
				return d, err
			}
			if err := add("power", Capability{Label: "電源", Kind: "boolean"}, powerValue, onOff(id), "turn_on", "turn_off"); err != nil {
				return d, err
			}
			modes := stringList(src.entity.Attributes["supported_color_modes"])
			hasMode := func(want string) bool {
				for _, m := range modes {
					if m == want {
						return true
					}
				}
				return false
			}
			for _, feature := range s.Features {
				switch feature {
				case "brightness":
					if len(modes) == 0 || len(modes) == 1 && hasMode("onoff") {
						return d, fmt.Errorf("%s: brightness is unsupported", s.ID)
					}
					if err := add("brightness", Capability{Label: "亮度", Kind: "number", Unit: "%", Min: ptr(0), Max: ptr(100), Step: ptr(1)}, func(e Entity) (any, error) {
						n, err := numeric(e.Attributes["brightness"])
						if err != nil {
							return nil, err
						}
						return math.Round(n * 100 / 255), nil
					}, parameterAction(id, "light", "turn_on", "brightness_pct", nil), "turn_on"); err != nil {
						return d, err
					}
				case "color":
					if !hasMode("rgb") && !hasMode("rgbw") && !hasMode("rgbww") && !hasMode("hs") && !hasMode("xy") {
						return d, fmt.Errorf("%s: color is unsupported", s.ID)
					}
					for index, role := range []string{"hue", "saturation"} {
						max := float64(360)
						label := "色相"
						if index == 1 {
							max = 100
							label = "飽和度"
						}
						reader := func(e Entity) (any, error) {
							v, err := hsColor(e)
							if err != nil {
								return nil, err
							}
							return v[index], nil
						}
						writer := func(e Entity, value any) (Action, error) {
							v, err := hsColor(e)
							if err != nil {
								return Action{}, err
							}
							v[index] = value.(float64)
							return Action{Domain: "light", Service: "turn_on", Data: map[string]any{"hs_color": v}, Target: map[string]any{"entity_id": id}}, nil
						}
						if err := add(role, Capability{Label: label, Kind: "number", Min: ptr(0), Max: ptr(max), Step: ptr(1)}, reader, writer, "turn_on"); err != nil {
							return d, err
						}
					}
				case "color_temperature":
					if !hasMode("color_temp") {
						return d, fmt.Errorf("%s: color temperature is unsupported", s.ID)
					}
					min, e1 := numeric(src.entity.Attributes["min_color_temp_kelvin"])
					max, e2 := numeric(src.entity.Attributes["max_color_temp_kelvin"])
					if e1 != nil || e2 != nil || min <= 0 || max < min {
						return d, fmt.Errorf("%s: invalid color temperature range", s.ID)
					}
					if err := add("color_temperature", Capability{Label: "色溫", Kind: "number", Unit: "K", Min: ptr(min), Max: ptr(max), Step: ptr(1)}, attributeNumber("color_temp_kelvin"), parameterAction(id, "light", "turn_on", "color_temp_kelvin", nil), "turn_on"); err != nil {
						return d, err
					}
				}
			}
		case "temperature", "humidity", "battery":
			if err := requireDomain("sensor"); err != nil {
				return d, err
			}
			unit, _ := src.entity.Attributes["unit_of_measurement"].(string)
			if unit == "" {
				unit = src.registry.Unit
			}
			if b := s.Bindings["value"].Unit; b != "" {
				if unit != "" && unit != b {
					return d, fmt.Errorf("%s: unit differs from HA", s.ID)
				}
				unit = b
			}
			spec := Capability{Label: "溫度", Kind: "number", Unit: "°C"}
			reader := numberState
			if s.Type == "temperature" {
				if unit != "°C" && unit != "°F" {
					return d, fmt.Errorf("%s requires temperature unit", s.ID)
				}
				reader = func(e Entity) (any, error) {
					n, err := numeric(e.State)
					if err != nil {
						return nil, err
					}
					return celsius(n, unit), nil
				}
			} else {
				if unit != "%" {
					return d, fmt.Errorf("%s requires percent unit", s.ID)
				}
				spec = Capability{Label: "濕度", Kind: "number", Unit: "%", Min: ptr(0), Max: ptr(100)}
				if s.Type == "battery" {
					spec.Label = "電量"
				}
			}
			if err := add("value", spec, reader, nil); err != nil {
				return d, err
			}
			if s.Type == "battery" {
				if err := add("low", Capability{Label: "低電量", Kind: "boolean", ValueLabels: map[string]string{"true": "電量偏低", "false": "正常"}}, func(e Entity) (any, error) {
					n, err := numeric(e.State)
					if err != nil {
						return nil, err
					}
					return n <= *s.LowBatteryThreshold, nil
				}, nil); err != nil {
					return d, err
				}
			}
		case "motion":
			if err := requireDomain("binary_sensor"); err != nil {
				return d, err
			}
			if err := add("value", Capability{Label: "移動", Kind: "boolean", ValueLabels: map[string]string{"true": "偵測到移動", "false": "未偵測到移動"}}, powerValue, nil); err != nil {
				return d, err
			}
		case "button":
			if err := requireDomain("button"); err != nil {
				return d, err
			}
			if err := add("action", Capability{Label: "執行", Kind: "action"}, func(Entity) (any, error) { return nil, nil }, func(_ Entity, v any) (Action, error) {
				if v != true {
					return Action{}, fmt.Errorf("action requires true")
				}
				return Action{Domain: "button", Service: "press", Target: map[string]any{"entity_id": id}}, nil
			}, "press"); err != nil {
				return d, err
			}
		case "select", "select_action":
			if err := requireDomain("select"); err != nil {
				return d, err
			}
			options := stringList(src.entity.Attributes["options"])
			if len(options) == 0 {
				return d, fmt.Errorf("%s: select options missing", s.ID)
			}
			reader := func(e Entity) (any, error) {
				for _, o := range options {
					if e.State == o {
						return o, nil
					}
				}
				return nil, fmt.Errorf("selection %q is not in options", e.State)
			}
			kind := "enum"
			if s.Type == "select_action" {
				kind = "enum_action"
				reader = func(Entity) (any, error) { return nil, nil }
			}
			if err := add("value", Capability{Label: "選項", Kind: kind, Options: options}, reader, parameterAction(id, "select", "select_option", "option", nil), "select_option"); err != nil {
				return d, err
			}
		case "stateless_switch":
			for _, role := range []string{"single", "double", "long"} {
				source, exists := sources[role]
				if !exists {
					continue
				}
				if domain(source.entity.ID) != "event" {
					return d, fmt.Errorf("%s: button events require HA event entities", s.ID)
				}
				eventTypes := stringList(source.entity.Attributes["event_types"])
				if len(eventTypes) != 1 {
					return d, fmt.Errorf("%s: each button source requires one declared event type", s.ID)
				}
				value := map[string]int{"single": 0, "double": 1, "long": 2}[role]
				label := map[string]string{"single": "單按", "double": "雙按", "long": "長按"}[role]
				spec := Capability{ID: s.ID + "." + role, Label: s.Name + " · " + label, Kind: "event"}
				d.capabilities = append(d.capabilities, haCapability{spec: spec, readID: source.entity.ID, eventValue: &value, eventType: eventTypes[0], read: func(e Entity) (any, error) {
					if e.Attributes["event_type"] != eventTypes[0] {
						return nil, fmt.Errorf("button has no matching observed event")
					}
					return e.State, nil
				}})
				desc.Capabilities[role] = spec.ID
			}
		}
		d.services = append(d.services, desc)
	}
	return d, nil
}

func hsColor(e Entity) ([]float64, error) {
	values, ok := e.Attributes["hs_color"].([]any)
	if !ok || len(values) != 2 {
		return nil, fmt.Errorf("current hue/saturation is unavailable")
	}
	a, e1 := numeric(values[0])
	b, e2 := numeric(values[1])
	if e1 != nil || e2 != nil {
		return nil, fmt.Errorf("invalid hue/saturation")
	}
	return []float64{a, b}, nil
}
