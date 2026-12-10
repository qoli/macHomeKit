package devices

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type NativeDescription struct {
	Capabilities []Capability `json:"capabilities"`
	Manufacturer string       `json:"manufacturer,omitempty"`
	Model        string       `json:"model,omitempty"`
}
type Observation struct {
	Available  bool   `json:"available"`
	CanWrite   bool   `json:"can_write"`
	Value      any    `json:"value,omitempty"`
	Inferred   bool   `json:"inferred,omitempty"`
	Error      string `json:"error,omitempty"`
	UpdatedAt  string `json:"updated_at"`
	EventValue *int   `json:"-"`
}
type NativeState struct {
	Ready  bool
	Error  string
	Values map[string]Observation
}
type NativeBackend interface {
	Describe(SourceReference) (NativeDescription, error)
	State(string) NativeState
	Invoke(context.Context, string, Command) error
	Reconcile(context.Context, []DeviceDefinition) error
	Bind(Observer)
}
type PythonSource struct {
	Backend  NativeBackend
	mu       sync.RWMutex
	active   map[string]*pythonDevice
	observer Observer
}
type nativeBinding struct {
	spec      Capability
	source    string
	event     *int
	transform func(any) (any, error)
}
type pythonDevice struct {
	backend  NativeBackend
	def      DeviceDefinition
	contract Contract
	bindings []nativeBinding
}

func (p *PythonSource) Bind(o Observer) {
	p.observer = o
	p.Backend.Bind(Observer{Changed: o.Changed, Event: func(e DeviceEvent) {
		p.mu.RLock()
		d := p.active[e.DeviceID]
		p.mu.RUnlock()
		if d == nil || e.SourceKey != SourceKey(*d.def.Source) {
			return
		}
		for _, b := range d.bindings {
			if b.source == e.Capability && b.event != nil && *b.event == e.Value {
				o.Event(DeviceEvent{DeviceID: e.DeviceID, Capability: b.spec.ID, Value: e.Value, Timestamp: e.Timestamp})
			}
		}
	}})
}
func (p *PythonSource) Prepare(_ context.Context, defs []DeviceDefinition) (Resolution, error) {
	r := Resolution{Devices: map[string]ResolvedDevice{}}
	plans := map[string]NativeDescription{}
	for _, def := range defs {
		desc, err := p.Backend.Describe(*def.Source)
		if err != nil {
			return r, failure("invalid_definition", "%s: %v", def.ID, err)
		}
		d, err := compilePython(def, desc, p.Backend)
		if err != nil {
			return r, failure("invalid_definition", "%s: %v", def.ID, err)
		}
		r.Devices[def.ID] = d
		plans[def.ID] = desc
	}
	var err error
	r.Plan, err = json.Marshal(plans)
	return r, err
}
func (p *PythonSource) Restore(defs []DeviceDefinition, plan json.RawMessage) (Resolution, error) {
	r := Resolution{Devices: map[string]ResolvedDevice{}, Plan: plan}
	var saved map[string]NativeDescription
	if err := json.Unmarshal(plan, &saved); err != nil {
		return r, err
	}
	for _, def := range defs {
		description, ok := saved[def.ID]
		if !ok {
			return r, failure("invalid_definition", "%s: approved Python description is missing", def.ID)
		}
		device, err := compilePython(def, description, p.Backend)
		if err != nil {
			return r, err
		}
		r.Devices[def.ID] = device
	}
	return r, nil
}
func (p *PythonSource) Commit(r Resolution) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.active = map[string]*pythonDevice{}
	for id, d := range r.Devices {
		p.active[id] = d.(*pythonDevice)
	}
}
func (p *PythonSource) Start(ctx context.Context, defs []DeviceDefinition) error {
	return p.Backend.Reconcile(ctx, defs)
}
func (d *pythonDevice) Contract() Contract { return d.contract }
func (d *pythonDevice) Values() []Value {
	state := d.backend.State(d.def.ID)
	out := make([]Value, 0, len(d.bindings))
	for _, b := range d.bindings {
		o, ok := state.Values[b.source]
		v := Value{Capability: b.spec, Available: state.Ready && o.Available, CanWrite: state.Ready && b.spec.Writable && o.CanWrite, Inferred: o.Inferred, Error: o.Error, UpdatedAt: o.UpdatedAt}
		switch {
		case !state.Ready:
			v.Error = state.Error
			if v.Error == "" {
				v.Error = "Python adapter is not ready"
			}
		case !ok:
			v.Error = "no observation for " + b.source
		case b.event != nil && (o.EventValue == nil || *o.EventValue != *b.event):
			v.Available = false
			v.Error = "no matching observed button event"
		case v.Available:
			v.Value = o.Value
			if b.transform != nil {
				value, err := b.transform(o.Value)
				if err != nil {
					v.Available = false
					v.Error = err.Error()
				} else {
					v.Value = value
				}
			}
		}
		if !v.Available {
			v.Value = nil
		}
		out = append(out, v)
	}
	return out
}
func (d *pythonDevice) Execute(ctx context.Context, c Command) error {
	s := d.backend.State(d.def.ID)
	if !s.Ready {
		return failure("not_ready", "Python adapter is not ready: %s", s.Error)
	}
	for _, b := range d.bindings {
		if b.spec.ID != c.Capability {
			continue
		}
		if !b.spec.Writable {
			return failure("read_only", "%s is read-only", c.Capability)
		}
		if o, ok := s.Values[b.source]; !ok || !o.CanWrite {
			return failure("source_unavailable", "%s control source is unavailable", c.Capability)
		}
		if err := d.backend.Invoke(ctx, d.def.ID, Command{Capability: b.source, Value: c.Value}); err != nil {
			return failure("backend_error", "%s/%s: %v", d.def.ID, c.Capability, err)
		}
		return nil
	}
	return failure("unknown_capability", "unknown capability %q", c.Capability)
}

func ValidStoreKey(s string) bool {
	return s != "" && s != "." && s != ".." && filepath.Base(s) == s && !strings.ContainsRune(s, '/') && !strings.ContainsRune(s, '\\') && !strings.ContainsRune(s, 0)
}
func (s SourceReference) Validate() error {
	if s.Type != "python" || !ValidStoreKey(s.Adapter) || !ValidStoreKey(s.ConfigRef) || s.DeviceKey == "" {
		return fmt.Errorf("Python source needs adapter, device_key and private config_ref")
	}
	if raw, err := hex.DecodeString(s.Revision); err != nil || len(raw) != 32 || strings.ToLower(s.Revision) != s.Revision {
		return fmt.Errorf("Python source must pin a SHA-256 adapter revision")
	}
	return nil
}

func SourceKey(s SourceReference) string {
	data, _ := json.Marshal(s)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func ValidateObservation(spec Capability, observation Observation) error {
	if _, err := time.Parse(time.RFC3339Nano, observation.UpdatedAt); err != nil {
		return fmt.Errorf("%s: observation needs an RFC3339 timestamp", spec.ID)
	}
	if observation.CanWrite && !spec.Writable {
		return fmt.Errorf("%s: read-only capability cannot accept commands", spec.ID)
	}
	if !observation.Available {
		if observation.Error == "" || observation.Value != nil {
			return fmt.Errorf("%s: unavailable observation needs an error and no value", spec.ID)
		}
		return nil
	}
	if observation.Error != "" && !observation.Inferred {
		return fmt.Errorf("%s: available observation has an error", spec.ID)
	}
	if spec.Kind == "event" {
		_, err := time.Parse(time.RFC3339Nano, fmt.Sprint(observation.Value))
		return err
	}
	if (spec.Kind == "action" || spec.Kind == "enum_action") && observation.Value == nil {
		return nil
	}
	return ValidateValue(spec, observation.Value)
}

type nativeRole struct {
	kind, unit         string
	writable, optional bool
	min, max           *float64
}

func nrole(kind string, writable bool) nativeRole { return nativeRole{kind: kind, writable: writable} }
func numberRole(unit string, writable bool, min, max *float64) nativeRole {
	return nativeRole{kind: "number", unit: unit, writable: writable, min: min, max: max}
}
func nativeProfileRoles(d DeviceDefinition) map[string]nativeRole {
	m := map[string]nativeRole{}
	optional := func(key string, spec nativeRole) { spec.optional = true; m[key] = spec }
	switch d.Profile {
	case "switch.v1":
		m["power"] = nrole("boolean", true)
	case "air_purifier.v1":
		m["power"] = nrole("boolean", true)
		for _, f := range d.Features {
			switch f {
			case "speed":
				m["speed"] = numberRole("%", true, ptr(0), ptr(100))
			case "automatic":
				m["automatic"] = nrole("boolean", true)
			}
		}
	case "fan.v1":
		m["power"] = nrole("boolean", true)
		optional("temperature", numberRole("°C", false, nil, nil))
		optional("humidity", numberRole("%", false, ptr(0), ptr(100)))
		optional("controls_locked", nrole("boolean", true))
		for _, f := range d.Features {
			if f == "speed" {
				m["speed"] = numberRole("%", true, ptr(0), ptr(100))
			}
			if f == "oscillation" {
				m["oscillation"] = nrole("boolean", true)
			}
		}
	case "climate.v1":
		m["power"] = nrole("boolean", true)
		m["mode"] = nrole("enum", true)
		m["target_temperature"] = numberRole("°C", true, nil, nil)
		m["temperature"] = numberRole("°C", false, nil, nil)
		m["activity"] = nrole("enum", false)
		optional("humidity", numberRole("%", false, ptr(0), ptr(100)))
		if contains(d.Features, "dehumidifier") {
			optional("target_humidity", numberRole("%", true, ptr(0), ptr(100)))
		}
	case "television.v1":
		m["power"] = nrole("boolean", false)
		m["power_off"] = nrole("action", true)
		for _, f := range d.Features {
			switch f {
			case "volume":
				m["volume"] = numberRole("%", false, ptr(0), ptr(100))
			case "volume_set":
				m["volume"] = numberRole("%", true, ptr(0), ptr(100))
			case "mute":
				m["mute"] = nrole("boolean", true)
			case "hdmi_arc":
				m["hdmi_arc"] = nrole("boolean", true)
			case "volume_step":
				m["volume_step"] = nrole("enum_action", true)
			case "source":
				m["source"] = nrole("enum", true)
			case "remote":
				m["remote_key"] = nrole("enum_action", true)
			case "wake":
				m["power_on"] = nrole("action", true)
			}
		}
		if contains(d.Features, "volume_set") {
			role := m["volume"]
			role.writable = true
			m["volume"] = role
		}
	}
	return m
}
func nativeServiceRoles(s ServiceDefinition) map[string]nativeRole {
	m := map[string]nativeRole{}
	switch s.Type {
	case "switch":
		m["value"] = nrole("boolean", true)
	case "outlet":
		m["value"] = nrole("boolean", true)
		m["in_use"] = nrole("boolean", false)
	case "light":
		m["value"] = nrole("boolean", true)
		for _, f := range s.Features {
			switch f {
			case "brightness":
				m["brightness"] = numberRole("%", true, ptr(0), ptr(100))
			case "color":
				m["hue"] = numberRole("", true, ptr(0), ptr(360))
				m["saturation"] = numberRole("%", true, ptr(0), ptr(100))
			case "color_temperature":
				m["color_temperature"] = numberRole("K", true, nil, nil)
			}
		}
	case "temperature":
		m["value"] = numberRole("°C", false, nil, nil)
	case "humidity", "battery":
		m["value"] = numberRole("%", false, ptr(0), ptr(100))
	case "motion":
		m["value"] = nrole("boolean", false)
	case "button":
		m["value"] = nrole("action", true)
	case "select":
		m["value"] = nrole("enum", true)
	case "select_action":
		m["value"] = nrole("enum_action", true)
	case "stateless_switch":
		for _, k := range []string{"single", "double", "long"} {
			spec := nrole("event", false)
			spec.optional = true
			m[k] = spec
		}
	}
	return m
}
func validateNativeBindings(bindings map[string]Binding, roles map[string]nativeRole) error {
	for key, role := range roles {
		if _, ok := bindings[key]; !ok && !role.optional {
			return fmt.Errorf("binding %q is required", key)
		}
	}
	for key, b := range bindings {
		if _, ok := roles[key]; !ok {
			return fmt.Errorf("unknown Python binding role %q", key)
		}
		if b.Capability == "" || b.EntityRef != (EntityRef{}) || b.Read != nil || b.Attribute != "" || b.Unit != "" {
			return fmt.Errorf("%s: Python binding must contain only capability", key)
		}
	}
	return nil
}
func validatePythonDefinition(d DeviceDefinition) error {
	if err := d.Source.Validate(); err != nil {
		return err
	}
	if len(d.Unmapped) != 0 || d.HomeKit.LegacyEntityID != "" {
		return fmt.Errorf("HA unmapped references and legacy_entity_id do not apply to Python sources")
	}
	if err := validateNativeBindings(d.Bindings, nativeProfileRoles(d)); err != nil {
		return err
	}
	if d.Profile == "accessory.v1" && len(d.Services) == 0 {
		return fmt.Errorf("accessory.v1 requires services")
	}
	seen := map[string]bool{}
	for _, s := range d.Services {
		if _, ok := serviceRoles[s.Type]; !ok || s.ID == "" || s.Name == "" || seen[s.ID] {
			return fmt.Errorf("invalid or duplicate service %q", s.ID)
		}
		seen[s.ID] = true
		features := map[string]bool{}
		for _, f := range s.Features {
			if s.Type != "light" || f != "brightness" && f != "color" && f != "color_temperature" || features[f] {
				return fmt.Errorf("%s: invalid feature %s", s.ID, f)
			}
			features[f] = true
		}
		if s.Type == "battery" {
			if s.LowBatteryThreshold == nil || *s.LowBatteryThreshold < 0 || *s.LowBatteryThreshold > 100 || math.IsNaN(*s.LowBatteryThreshold) {
				return fmt.Errorf("%s: explicit battery threshold in 0..100 is required", s.ID)
			}
		} else if s.LowBatteryThreshold != nil {
			return fmt.Errorf("%s: battery threshold applies only to battery", s.ID)
		}
		if len(s.Bindings) == 0 {
			return fmt.Errorf("%s requires bindings", s.ID)
		}
		if err := validateNativeBindings(s.Bindings, nativeServiceRoles(s)); err != nil {
			return fmt.Errorf("%s: %w", s.ID, err)
		}
	}
	return nil
}

func ValidateDescription(d NativeDescription) error {
	seen := map[string]bool{}
	if len(d.Capabilities) == 0 {
		return fmt.Errorf("adapter describes no capabilities")
	}
	for _, c := range d.Capabilities {
		if c.ID == "" || c.Label == "" || seen[c.ID] {
			return fmt.Errorf("capability IDs and labels must be present and unique")
		}
		seen[c.ID] = true
		switch c.Kind {
		case "boolean", "number", "enum", "action", "enum_action", "event":
		default:
			return fmt.Errorf("%s: unsupported kind %q", c.ID, c.Kind)
		}
		if c.Kind == "event" && c.Writable {
			return fmt.Errorf("%s: events are read-only", c.ID)
		}
		for _, n := range []*float64{c.Min, c.Max, c.Step} {
			if n != nil && (math.IsNaN(*n) || math.IsInf(*n, 0)) {
				return fmt.Errorf("%s: non-finite metadata", c.ID)
			}
		}
		if c.Min != nil && c.Max != nil && *c.Min > *c.Max || c.Step != nil && *c.Step <= 0 {
			return fmt.Errorf("%s: invalid range or step", c.ID)
		}
		if c.Kind == "enum" || c.Kind == "enum_action" {
			if len(c.Options) == 0 {
				return fmt.Errorf("%s: enum requires options", c.ID)
			}
			opts := map[string]bool{}
			for _, opt := range c.Options {
				if opt == "" || opts[opt] {
					return fmt.Errorf("%s: invalid enum options", c.ID)
				}
				opts[opt] = true
			}
		}
	}
	return nil
}

func compilePython(def DeviceDefinition, desc NativeDescription, backend NativeBackend) (*pythonDevice, error) {
	if err := ValidateDescription(desc); err != nil {
		return nil, err
	}
	d := &pythonDevice{backend: backend, def: def, contract: Contract{Manufacturer: desc.Manufacturer, Model: desc.Model}}
	available := map[string]Capability{}
	for _, c := range desc.Capabilities {
		available[c.ID] = c
	}
	add := func(id, label string, binding Binding, role nativeRole) error {
		c, ok := available[binding.Capability]
		if !ok || c.Kind != role.kind || c.Unit != role.unit || role.writable && !c.Writable {
			return fmt.Errorf("%s: adapter capability %q does not support the required type, unit or command", id, binding.Capability)
		}
		if role.min != nil {
			if c.Min != nil && *c.Min < *role.min {
				return fmt.Errorf("%s: adapter minimum is outside profile range", id)
			}
			if c.Min == nil {
				c.Min = role.min
			}
		}
		if role.max != nil {
			if c.Max != nil && *c.Max > *role.max {
				return fmt.Errorf("%s: adapter maximum is outside profile range", id)
			}
			if c.Max == nil {
				c.Max = role.max
			}
		}
		if role.kind == "number" && (id == "target_temperature" || strings.HasSuffix(id, ".color_temperature")) && (c.Min == nil || c.Max == nil || strings.HasSuffix(id, ".color_temperature") && *c.Min <= 0) {
			return fmt.Errorf("%s requires an actual supported range", id)
		}
		if label == id {
			label = c.Label
		}
		c.ID, c.Label, c.Writable = id, label, role.writable
		d.bindings = append(d.bindings, nativeBinding{spec: c, source: binding.Capability})
		return nil
	}
	roles := nativeProfileRoles(def)
	keys := make([]string, 0, len(def.Bindings))
	for key := range def.Bindings {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if err := add(key, key, def.Bindings[key], roles[key]); err != nil {
			return nil, err
		}
	}
	for _, s := range def.Services {
		service := ServiceDescriptor{ID: s.ID, Name: s.Name, Type: s.Type, Capabilities: map[string]string{}}
		roles := nativeServiceRoles(s)
		keys := make([]string, 0, len(s.Bindings))
		for key := range s.Bindings {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			role := key
			if key == "value" {
				switch s.Type {
				case "switch", "outlet", "light":
					role = "power"
				case "button":
					role = "action"
				}
			}
			id := s.ID + "." + role
			label := available[s.Bindings[key].Capability].Label
			if err := add(id, s.Name+" · "+label, s.Bindings[key], roles[key]); err != nil {
				return nil, err
			}
			if s.Type == "stateless_switch" {
				value := map[string]int{"single": 0, "double": 1, "long": 2}[key]
				d.bindings[len(d.bindings)-1].event = &value
			}
			service.Capabilities[role] = id
		}
		if s.Type == "battery" {
			b := nativeBinding{spec: Capability{ID: s.ID + ".low", Label: s.Name + " · 低電量", Kind: "boolean"}, source: s.Bindings["value"].Capability, transform: func(v any) (any, error) { n, err := numeric(v); return n <= *s.LowBatteryThreshold, err }}
			d.bindings = append(d.bindings, b)
			service.Capabilities["low"] = b.spec.ID
		}
		d.contract.Services = append(d.contract.Services, service)
	}
	if def.Profile == "climate.v1" {
		for _, b := range d.bindings {
			if b.spec.ID == "mode" {
				if contains(def.Features, "dehumidifier") && (!contains(b.spec.Options, "dry") || !contains(b.spec.Options, "off")) {
					return nil, fmt.Errorf("dehumidifier requires dry and off modes")
				}
				for _, opt := range b.spec.Options {
					if _, ok := HVACMode[opt]; !ok && !(contains(def.Features, "dehumidifier") && opt == "dry") {
						return nil, fmt.Errorf("unsupported thermostat mode %q", opt)
					}
				}
			}
			if b.spec.ID == "activity" {
				for _, opt := range b.spec.Options {
					if _, ok := HVACAction[opt]; !ok && !(contains(def.Features, "dehumidifier") && opt == "drying") {
						return nil, fmt.Errorf("unsupported thermostat activity %q", opt)
					}
				}
			}
		}
	}
	if def.Profile == "television.v1" {
		for i := range d.bindings {
			b := &d.bindings[i]
			if b.spec.ID == "source" {
				opts := []string{}
				for _, input := range def.Inputs {
					if !contains(b.spec.Options, input.Source) {
						return nil, fmt.Errorf("input %q is not supported by adapter", input.Source)
					}
					opts = append(opts, input.Source)
				}
				b.spec.Options = opts
			}
		}
	}
	seen := map[string]bool{}
	for _, b := range d.bindings {
		if seen[b.spec.ID] {
			return nil, fmt.Errorf("duplicate exposed capability %q", b.spec.ID)
		}
		seen[b.spec.ID] = true
		d.contract.Capabilities = append(d.contract.Capabilities, b.spec)
	}
	return d, nil
}
func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}
