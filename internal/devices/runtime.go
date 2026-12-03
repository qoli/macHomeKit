package devices

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
)

type capabilityBinding struct {
	spec            Capability
	readID, writeID string
	read            func(Entity) (any, error)
	write           func(Entity, any) (Action, error)
	canWrite        func(Entity) bool
	eventValue      *int
	eventType       string
}

type compiledDevice struct {
	definition   DeviceDefinition
	capabilities []capabilityBinding
	services     []ServiceDescriptor
}

// Runtime owns the observed state and the active device definition. The same
// Set is consumed by both controllers; neither controller interprets HA fields.
type Runtime struct {
	mu             sync.RWMutex
	backend        Backend
	entities       map[string]Entity
	active         *Set
	suspended      bool
	listeners      map[chan struct{}]struct{}
	eventListeners map[*eventQueue]*Set
}

type Set struct {
	runtime    *Runtime
	definition Definition
	revision   string
	devices    []compiledDevice
}

func New(backend Backend) *Runtime {
	return &Runtime{backend: backend, entities: map[string]Entity{}, suspended: true, listeners: map[chan struct{}]struct{}{}, eventListeners: map[*eventQueue]*Set{}}
}

func (r *Runtime) Prepare(ctx context.Context, d Definition) (*Set, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	if !r.backend.Ready() {
		return nil, failure("not_ready", "HA runtime is not ready")
	}
	inv, err := r.backend.Inventory(ctx)
	if err != nil {
		return nil, failure("backend_error", "read HA inventory: %v", err)
	}
	set := &Set{runtime: r, definition: d, revision: d.Revision()}
	for _, def := range d.Devices {
		compiled, err := compile(def, inv)
		if err != nil {
			return nil, failure("invalid_definition", "%s: %v", def.ID, err)
		}
		set.devices = append(set.devices, compiled)
	}
	r.mu.Lock()
	for _, entity := range inv.Entities {
		r.merge(entity)
	}
	r.mu.Unlock()
	return set, nil
}

func (r *Runtime) Activate(set *Set) {
	r.mu.Lock()
	r.active = set
	r.suspended = false
	r.notify()
	r.mu.Unlock()
}

func (r *Runtime) Current() (*Set, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.active == nil {
		return nil, failure("not_ready", "device definition has not been resolved against HA")
	}
	return r.active, nil
}

func (s *Set) Definition() Definition { return s.definition }
func (s *Set) Revision() string       { return s.revision }

func (r *Runtime) List() ([]Snapshot, error) {
	s, err := r.Current()
	if err != nil {
		return nil, err
	}
	return s.List()
}
func (r *Runtime) Get(id string) (Snapshot, error) {
	s, err := r.Current()
	if err != nil {
		return Snapshot{}, err
	}
	return s.Get(id)
}
func (r *Runtime) Execute(ctx context.Context, id string, c Command) (Receipt, error) {
	s, err := r.Current()
	if err != nil {
		return Receipt{}, err
	}
	return s.Execute(ctx, id, c)
}

func (s *Set) List() ([]Snapshot, error) {
	result := make([]Snapshot, 0, len(s.devices))
	for _, d := range s.devices {
		result = append(result, s.snapshot(d))
	}
	return result, nil
}
func (s *Set) Get(id string) (Snapshot, error) {
	for _, d := range s.devices {
		if d.definition.ID == id {
			return s.snapshot(d), nil
		}
	}
	return Snapshot{}, failure("unknown_device", "unknown device %q", id)
}

func (s *Set) snapshot(d compiledDevice) Snapshot {
	out := Snapshot{ProtocolVersion: Version, Revision: s.revision, ID: d.definition.ID, Name: d.definition.Name, Profile: d.definition.Profile, HomeKit: Publication{Mode: d.definition.HomeKit.Mode, Port: d.definition.HomeKit.Port}, Capabilities: []Value{}, Services: d.services, Inputs: d.definition.Inputs}
	ready := s.runtime.backend.Ready()
	s.runtime.mu.RLock()
	defer s.runtime.mu.RUnlock()
	ready = ready && !s.runtime.suspended
	for _, binding := range d.capabilities {
		value := Value{Capability: binding.spec}
		entity, ok := s.runtime.entities[binding.readID]
		writeEntity, writeExists := s.runtime.entities[binding.writeID]
		value.CanWrite = ready && binding.write != nil && writeExists && writableSource(writeEntity)
		if value.CanWrite && binding.canWrite != nil {
			value.CanWrite = binding.canWrite(writeEntity)
		}
		switch {
		case !ready:
			value.Error = "HA runtime is not ready"
		case !ok:
			value.Error = "source entity is missing: " + binding.readID
		case entity.State == "unknown" && binding.spec.Kind == "event":
			value.Error = "尚未接收到按鍵事件"
		case !online(entity) && !((binding.spec.Kind == "action" || binding.spec.Kind == "enum_action") && writableSource(entity)):
			value.Error = "source entity is " + entity.State
		default:
			observed, err := binding.read(entity)
			if err != nil {
				value.Error = err.Error()
			} else {
				value.Value = observed
				value.Available = true
			}
		}
		value.UpdatedAt = entity.UpdatedAt
		out.Capabilities = append(out.Capabilities, value)
	}
	return out
}

func (s *Set) Execute(ctx context.Context, id string, command Command) (Receipt, error) {
	s.runtime.mu.RLock()
	suspended := s.runtime.suspended
	s.runtime.mu.RUnlock()
	if suspended || !s.runtime.backend.Ready() {
		return Receipt{}, failure("not_ready", "HA runtime is not ready")
	}
	for _, d := range s.devices {
		if d.definition.ID != id {
			continue
		}
		for _, binding := range d.capabilities {
			if binding.spec.ID != command.Capability {
				continue
			}
			if binding.write == nil {
				return Receipt{}, failure("read_only", "%s/%s is read-only", id, command.Capability)
			}
			s.runtime.mu.RLock()
			entity, ok := s.runtime.entities[binding.writeID]
			s.runtime.mu.RUnlock()
			if !ok || !writableSource(entity) || binding.canWrite != nil && !binding.canWrite(entity) {
				return Receipt{}, failure("source_unavailable", "%s/%s control source is unavailable", id, command.Capability)
			}
			if err := checkValue(binding.spec, command.Value); err != nil {
				return Receipt{}, failure("invalid_value", "%s/%s: %v", id, command.Capability, err)
			}
			action, err := binding.write(entity, command.Value)
			if err != nil {
				return Receipt{}, failure("invalid_value", "%s/%s: %v", id, command.Capability, err)
			}
			if err = s.runtime.backend.Invoke(ctx, action); err != nil {
				return Receipt{}, failure("backend_error", "%s/%s: %v", id, command.Capability, err)
			}
			return Receipt{ProtocolVersion: Version, DeviceID: id, Capability: command.Capability, Status: "accepted"}, nil
		}
		return Receipt{}, failure("unknown_capability", "unknown capability %q on %s", command.Capability, id)
	}
	return Receipt{}, failure("unknown_device", "unknown device %q", id)
}

func (r *Runtime) Update(entity Entity) {
	r.mu.Lock()
	previous := r.entities[entity.ID]
	r.merge(entity)
	if current := r.entities[entity.ID]; current.UpdatedAt == entity.UpdatedAt && current.State == entity.State {
		r.emitEntityEvent(entity, previous)
	}
	r.notify()
	r.mu.Unlock()
}
func (r *Runtime) Remove(id string) {
	r.mu.Lock()
	delete(r.entities, id)
	r.notify()
	r.mu.Unlock()
}
func (r *Runtime) Changed() { r.mu.Lock(); r.notify(); r.mu.Unlock() }

// A restarted HA process must resolve the definition and obtain a fresh
// inventory before previous device bindings become usable again.
func (r *Runtime) Suspend() {
	r.mu.Lock()
	r.suspended = true
	r.entities = map[string]Entity{}
	r.notify()
	r.mu.Unlock()
}

func (r *Runtime) merge(entity Entity) {
	old, exists := r.entities[entity.ID]
	if exists {
		before, e1 := time.Parse(time.RFC3339Nano, old.UpdatedAt)
		after, e2 := time.Parse(time.RFC3339Nano, entity.UpdatedAt)
		if e1 == nil && e2 == nil && before.After(after) {
			return
		}
	}
	r.entities[entity.ID] = entity
}

// Subscribers receive invalidations, not a lossy event queue. One pending
// signal means "read the latest full snapshot"; changes can be coalesced.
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

func online(e Entity) bool { return e.State != "unavailable" && e.State != "unknown" && e.State != "" }

func numeric(value any) (float64, error) {
	var n float64
	switch v := value.(type) {
	case float64:
		n = v
	case string:
		var err error
		n, err = strconv.ParseFloat(v, 64)
		if err != nil {
			return 0, fmt.Errorf("not a numeric value: %q", v)
		}
	default:
		return 0, fmt.Errorf("missing or non-numeric value")
	}
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, fmt.Errorf("non-finite numeric value")
	}
	return n, nil
}
func checkValue(c Capability, value any) error {
	switch c.Kind {
	case "boolean", "action":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("expected boolean")
		}
	case "number":
		n, ok := value.(float64)
		if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
			return fmt.Errorf("expected finite number")
		}
		if c.Min != nil && n < *c.Min || c.Max != nil && n > *c.Max {
			return fmt.Errorf("value is outside the supported range")
		}
	case "enum", "enum_action":
		v, ok := value.(string)
		if !ok {
			return fmt.Errorf("expected enum string")
		}
		for _, o := range c.Options {
			if o == v {
				return nil
			}
		}
		return fmt.Errorf("unsupported value %q", v)
	}
	return nil
}
func domain(id string) string { d, _, _ := strings.Cut(id, "."); return d }
func ptr(v float64) *float64  { return &v }

func writableSource(e Entity) bool { return e.State != "unavailable" && e.State != "" }
