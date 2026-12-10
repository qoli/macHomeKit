package devices

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// Contract is approved configuration, not a cache of physical device readings.
type Contract struct {
	Capabilities []Capability        `json:"capabilities"`
	Services     []ServiceDescriptor `json:"services,omitempty"`
	Manufacturer string              `json:"manufacturer,omitempty"`
	Model        string              `json:"model,omitempty"`
}

type ResolvedDevice interface {
	Contract() Contract
	Values() []Value
	Execute(context.Context, Command) error
}

type Resolution struct {
	Devices map[string]ResolvedDevice
	Plan    json.RawMessage
}

type Observer struct {
	Changed func()
	Event   func(DeviceEvent)
}

// Prepare and Restore never issue device commands. Only Start starts workers.
type Source interface {
	Bind(Observer)
	Prepare(context.Context, []DeviceDefinition) (Resolution, error)
	Restore([]DeviceDefinition, json.RawMessage) (Resolution, error)
	Commit(Resolution)
	Start(context.Context, []DeviceDefinition) error
}

type resolvedDevice struct {
	definition DeviceDefinition
	device     ResolvedDevice
}

type Runtime struct {
	mu             sync.RWMutex
	sources        map[string]Source
	ha             *haSource
	active         *Set
	listeners      map[chan struct{}]struct{}
	eventListeners map[*eventQueue]*Set
}

type Set struct {
	runtime     *Runtime
	definition  Definition
	revision    string
	devices     []resolvedDevice
	resolutions map[string]Resolution
}

func New(backend Backend) *Runtime {
	r := &Runtime{sources: map[string]Source{}, listeners: map[chan struct{}]struct{}{}, eventListeners: map[*eventQueue]*Set{}}
	if backend != nil {
		r.ha = newHASource(backend)
		r.RegisterSource("ha", r.ha)
	}
	return r
}

// RegisterSource is called during host construction, before serving requests.
func (r *Runtime) RegisterSource(kind string, source Source) {
	r.sources[kind] = source
	source.Bind(Observer{Changed: r.Changed, Event: r.emitEvent})
}

func groupDefinitions(d Definition) map[string][]DeviceDefinition {
	groups := map[string][]DeviceDefinition{}
	for _, def := range d.Devices {
		groups[def.SourceType()] = append(groups[def.SourceType()], def)
	}
	return groups
}

func (r *Runtime) Prepare(ctx context.Context, d Definition) (*Set, error) {
	return r.resolve(d, func(s Source, defs []DeviceDefinition, _ string) (Resolution, error) { return s.Prepare(ctx, defs) })
}

// RefreshSource re-resolves only the restarted source. A broken installation in
// another source cannot prevent fresh observations from this one becoming usable.
func (r *Runtime) RefreshSource(ctx context.Context, kind string) (*Set, error) {
	current, err := r.Current()
	if err != nil {
		return nil, err
	}
	return r.resolve(current.definition, func(source Source, defs []DeviceDefinition, name string) (Resolution, error) {
		if name == kind {
			if refresher, ok := source.(interface {
				Refresh(context.Context, []DeviceDefinition, json.RawMessage) (Resolution, error)
			}); ok {
				return refresher.Refresh(ctx, defs, current.resolutions[name].Plan)
			}
			return source.Prepare(ctx, defs)
		}
		return current.resolutions[name], nil
	})
}

func (r *Runtime) resolve(d Definition, resolve func(Source, []DeviceDefinition, string) (Resolution, error)) (*Set, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	set := &Set{runtime: r, definition: d, revision: d.Revision(), resolutions: map[string]Resolution{}}
	groups := groupDefinitions(d)
	kinds := make([]string, 0, len(groups))
	for kind := range groups {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		source, ok := r.sources[kind]
		if !ok {
			return nil, failure("invalid_definition", "source %q is not installed", kind)
		}
		resolution, err := resolve(source, groups[kind], kind)
		if err != nil {
			return nil, fmt.Errorf("%s source: %w", kind, err)
		}
		if len(resolution.Devices) != len(groups[kind]) {
			return nil, failure("invalid_definition", "%s resolved a different device collection", kind)
		}
		set.resolutions[kind] = resolution
	}
	for _, def := range d.Devices {
		device := set.resolutions[def.SourceType()].Devices[def.ID]
		if device == nil {
			return nil, failure("invalid_definition", "%s: source did not resolve device", def.ID)
		}
		set.devices = append(set.devices, resolvedDevice{def, device})
	}
	return set, nil
}

func (r *Runtime) Activate(set *Set) {
	r.mu.Lock()
	r.active = set
	r.mu.Unlock()
	for kind, source := range r.sources {
		source.Commit(set.resolutions[kind])
	}
	r.Changed()
}

func (r *Runtime) StartSources(ctx context.Context) error {
	set, err := r.Current()
	if err != nil {
		return err
	}
	groups := groupDefinitions(set.definition)
	var errs []error
	kinds := make([]string, 0, len(r.sources))
	for kind := range r.sources {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	for _, kind := range kinds {
		if err := r.sources[kind].Start(ctx, groups[kind]); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", kind, err))
		}
	}
	return errors.Join(errs...)
}

func (r *Runtime) Current() (*Set, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.active == nil {
		return nil, failure("not_ready", "device definition has not been resolved")
	}
	return r.active, nil
}

func (s *Set) Definition() Definition { return s.definition }
func (s *Set) Revision() string       { return s.revision }

// Controller follows fresh source resolutions without rebuilding HAP identity.
func (s *Set) Controller() Protocol { return s.runtime }
func (r *Runtime) List() ([]Snapshot, error) {
	s, e := r.Current()
	if e != nil {
		return nil, e
	}
	return s.List()
}
func (r *Runtime) Get(id string) (Snapshot, error) {
	s, e := r.Current()
	if e != nil {
		return Snapshot{}, e
	}
	return s.Get(id)
}
func (r *Runtime) Execute(ctx context.Context, id string, c Command) (Receipt, error) {
	s, e := r.Current()
	if e != nil {
		return Receipt{}, e
	}
	return s.Execute(ctx, id, c)
}

func (s *Set) List() ([]Snapshot, error) {
	out := make([]Snapshot, 0, len(s.devices))
	for _, d := range s.devices {
		out = append(out, s.snapshot(d))
	}
	return out, nil
}
func (s *Set) Get(id string) (Snapshot, error) {
	for _, d := range s.devices {
		if d.definition.ID == id {
			return s.snapshot(d), nil
		}
	}
	return Snapshot{}, failure("unknown_device", "unknown device %q", id)
}
func (s *Set) snapshot(d resolvedDevice) Snapshot {
	c := d.device.Contract()
	return Snapshot{ProtocolVersion: Version, Revision: s.revision, ID: d.definition.ID, Name: d.definition.Name, Profile: d.definition.Profile, HomeKit: Publication{Mode: d.definition.HomeKit.Mode, Port: d.definition.HomeKit.Port}, Capabilities: d.device.Values(), Services: c.Services, Inputs: d.definition.Inputs, Manufacturer: c.Manufacturer, Model: c.Model}
}
func (s *Set) Execute(ctx context.Context, id string, c Command) (Receipt, error) {
	for _, d := range s.devices {
		if d.definition.ID != id {
			continue
		}
		for _, spec := range d.device.Contract().Capabilities {
			if spec.ID != c.Capability {
				continue
			}
			if !spec.Writable {
				return Receipt{}, failure("read_only", "%s/%s is read-only", id, c.Capability)
			}
			if err := ValidateValue(spec, c.Value); err != nil {
				return Receipt{}, failure("invalid_value", "%s/%s: %v", id, c.Capability, err)
			}
			if err := d.device.Execute(ctx, c); err != nil {
				return Receipt{}, err
			}
			return Receipt{ProtocolVersion: Version, DeviceID: id, Capability: c.Capability, Status: "accepted"}, nil
		}
		return Receipt{}, failure("unknown_capability", "unknown capability %q on %s", c.Capability, id)
	}
	return Receipt{}, failure("unknown_device", "unknown device %q", id)
}

func (r *Runtime) Changed() { r.mu.Lock(); r.notify(); r.mu.Unlock() }
func (r *Runtime) Subscribe() (<-chan struct{}, func()) {
	c := make(chan struct{}, 1)
	r.mu.Lock()
	r.listeners[c] = struct{}{}
	r.mu.Unlock()
	return c, func() { r.mu.Lock(); delete(r.listeners, c); r.mu.Unlock() }
}
func (s *Set) Subscribe() (<-chan struct{}, func()) { return s.runtime.Subscribe() }
func (r *Runtime) notify() {
	for c := range r.listeners {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// Equality excludes observations and source-private transport plans.
func (s *Set) SameContract(other *Set) bool {
	if s.revision != other.revision || len(s.devices) != len(other.devices) {
		return false
	}
	for _, d := range s.devices {
		found := false
		for _, o := range other.devices {
			if o.definition.ID == d.definition.ID {
				left, _ := json.Marshal(d.device.Contract())
				right, _ := json.Marshal(o.device.Contract())
				found = bytes.Equal(left, right)
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func (s *Set) ContractChanges(other *Set) string {
	changes := map[string]any{}
	for _, d := range s.devices {
		for _, o := range other.devices {
			if d.definition.ID == o.definition.ID {
				left, _ := json.Marshal(d.device.Contract())
				right, _ := json.Marshal(o.device.Contract())
				if !bytes.Equal(left, right) {
					changes[d.definition.ID] = map[string]Contract{"approved": d.device.Contract(), "observed": o.device.Contract()}
				}
			}
		}
	}
	raw, _ := json.Marshal(changes)
	return string(raw)
}

type savedContract struct {
	Version  int                        `json:"version"`
	Revision string                     `json:"revision"`
	Plans    map[string]json.RawMessage `json:"plans"`
}

func ContractPath(dir string, d Definition) string {
	return filepath.Join(dir, "device-contracts", d.Revision()+".json")
}
func (s *Set) SaveContract(dir string) error {
	plan := savedContract{Version: 1, Revision: s.revision, Plans: map[string]json.RawMessage{}}
	for kind, r := range s.resolutions {
		plan.Plans[kind] = r.Plan
	}
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	path := ContractPath(dir, s.definition)
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err = os.WriteFile(path+".new", append(data, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}
func (r *Runtime) Restore(dir string, d Definition) (*Set, error) {
	data, err := os.ReadFile(ContractPath(dir, d))
	if err != nil {
		return nil, err
	}
	var saved savedContract
	if err = json.Unmarshal(data, &saved); err != nil {
		return nil, err
	}
	if saved.Version != 1 || saved.Revision != d.Revision() {
		return nil, failure("invalid_definition", "saved device contract does not match definition")
	}
	return r.resolve(d, func(source Source, defs []DeviceDefinition, kind string) (Resolution, error) {
		plan, ok := saved.Plans[kind]
		if !ok {
			return Resolution{}, failure("invalid_definition", "saved %s source contract is missing", kind)
		}
		return source.Restore(defs, plan)
	})
}
