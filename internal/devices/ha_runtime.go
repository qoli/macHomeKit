package devices

import (
	"context"
	"encoding/json"
	"log"
	"sync"
	"time"
)

type haCapability struct {
	spec             Capability
	readID, writeID  string
	read             func(Entity) (any, error)
	write            func(Entity, any) (Action, error)
	canWrite         func(Entity) bool
	inferUnavailable func(Entity) (any, bool)
	eventValue       *int
	eventType        string
}
type haDevice struct {
	definition   DeviceDefinition
	capabilities []haCapability
	services     []ServiceDescriptor
}
type haSource struct {
	mu        sync.RWMutex
	backend   Backend
	entities  map[string]Entity
	active    []*haResolved
	suspended bool
	observer  Observer
}
type haResolved struct {
	source   *haSource
	compiled haDevice
	fresh    bool
}

func newHASource(b Backend) *haSource {
	return &haSource{backend: b, entities: map[string]Entity{}, suspended: true}
}
func (h *haSource) Bind(o Observer) { h.observer = o }
func (h *haSource) Prepare(ctx context.Context, defs []DeviceDefinition) (Resolution, error) {
	return h.prepare(ctx, defs, nil)
}

func (h *haSource) Refresh(ctx context.Context, defs []DeviceDefinition, plan json.RawMessage) (Resolution, error) {
	var approved Inventory
	if err := json.Unmarshal(plan, &approved); err != nil {
		return Resolution{}, err
	}
	return h.prepare(ctx, defs, &approved)
}

func (h *haSource) prepare(ctx context.Context, defs []DeviceDefinition, approved *Inventory) (Resolution, error) {
	if !h.backend.Ready() {
		return Resolution{}, failure("not_ready", "HA runtime is not ready")
	}
	inv, err := h.backend.Inventory(ctx)
	if err != nil {
		return Resolution{}, failure("backend_error", "read HA inventory: %v", err)
	}
	metadata := inv
	if approved != nil {
		metadata = retainApprovedFanSteps(inv, *approved)
	}
	r, err := h.resolve(defs, metadata, true)
	if err != nil {
		return r, err
	}
	h.mu.Lock()
	for _, e := range inv.Entities {
		h.merge(e)
	}
	h.mu.Unlock()
	return r, nil
}

// Xiaomi initially omits percentage_step after HA ready, then supplies it in a
// later state event. The already approved UI step remains configuration. Only
// compilation uses it; the observed entities below retain the actual payload.
func retainApprovedFanSteps(inv, approved Inventory) Inventory {
	oldEntities := map[string]Entity{}
	for _, e := range approved.Entities {
		oldEntities[e.ID] = e
	}
	oldRegistry := map[string]RegistryEntity{}
	for _, r := range approved.Registry.Entities {
		oldRegistry[r.ID] = r
	}
	oldIDs := map[string]string{}
	for _, r := range inv.Registry.Entities {
		if old, ok := oldRegistry[r.ID]; ok && old.UniqueID == r.UniqueID && old.Platform == r.Platform {
			oldIDs[r.EntityID] = old.EntityID
		}
	}
	metadata := inv
	metadata.Entities = append([]Entity(nil), inv.Entities...)
	for index, e := range metadata.Entities {
		if domain(e.ID) != "fan" {
			continue
		}
		if _, ok := e.Attributes["percentage_step"].(float64); ok {
			continue
		}
		oldID := e.ID
		if id, ok := oldIDs[e.ID]; ok {
			oldID = id
		}
		step, ok := oldEntities[oldID].Attributes["percentage_step"].(float64)
		if !ok {
			continue
		}
		attributes := map[string]any{}
		for key, value := range e.Attributes {
			attributes[key] = value
		}
		attributes["percentage_step"] = step
		metadata.Entities[index].Attributes = attributes
		log.Printf("HA retained approved fan percentage_step while live metadata is absent: %s", e.ID)
	}
	return metadata
}
func (h *haSource) resolve(defs []DeviceDefinition, inv Inventory, fresh bool) (Resolution, error) {
	r := Resolution{Devices: map[string]ResolvedDevice{}}
	for _, def := range defs {
		d, err := compile(def, inv)
		if err != nil {
			return r, failure("invalid_definition", "%s: %v", def.ID, err)
		}
		r.Devices[def.ID] = &haResolved{source: h, compiled: d, fresh: fresh}
	}
	// Persist only resolution metadata. No state, last_updated, current readings,
	// device registry payload or runtime credentials enter the approved contract.
	metadata := Inventory{Registry: Registry{Entities: inv.Registry.Entities}, Services: inv.Services}
	keys := []string{"supported_features", "percentage_step", "temperature_unit", "min_temp", "max_temp", "target_temp_step", "min_humidity", "max_humidity", "target_humidity_step", "hvac_modes", "unit_of_measurement", "supported_color_modes", "min_color_temp_kelvin", "max_color_temp_kelvin", "options", "event_types"}
	for _, e := range inv.Entities {
		attrs := map[string]any{}
		for _, key := range keys {
			if v, ok := e.Attributes[key]; ok {
				attrs[key] = v
			}
		}
		metadata.Entities = append(metadata.Entities, Entity{ID: e.ID, State: "unavailable", Attributes: attrs})
	}
	var err error
	r.Plan, err = json.Marshal(metadata)
	return r, err
}
func (h *haSource) Restore(defs []DeviceDefinition, plan json.RawMessage) (Resolution, error) {
	var inv Inventory
	if err := json.Unmarshal(plan, &inv); err != nil {
		return Resolution{}, err
	}
	return h.resolve(defs, inv, false)
}
func (h *haSource) Commit(r Resolution) {
	h.mu.Lock()
	h.active = nil
	fresh := len(r.Devices) > 0
	for _, d := range r.Devices {
		resolved := d.(*haResolved)
		h.active = append(h.active, resolved)
		fresh = fresh && resolved.fresh
	}
	h.suspended = !fresh || !h.backend.Ready()
	h.mu.Unlock()
}
func (h *haSource) Start(context.Context, []DeviceDefinition) error { return nil }
func (d *haResolved) Contract() Contract {
	c := Contract{Services: d.compiled.services, Manufacturer: "HA integration"}
	for _, b := range d.compiled.capabilities {
		c.Capabilities = append(c.Capabilities, b.spec)
	}
	return c
}
func (d *haResolved) Values() []Value {
	h := d.source
	ready := h.backend.Ready()
	h.mu.RLock()
	defer h.mu.RUnlock()
	ready = ready && !h.suspended
	out := make([]Value, 0, len(d.compiled.capabilities))
	for _, binding := range d.compiled.capabilities {
		value := Value{Capability: binding.spec}
		entity, ok := h.entities[binding.readID]
		writeEntity, writeExists := h.entities[binding.writeID]
		value.CanWrite = ready && binding.write != nil && writeExists && writeEntity.SourceError == "" && writableSource(writeEntity)
		if value.CanWrite && binding.canWrite != nil {
			value.CanWrite = binding.canWrite(writeEntity)
		}
		switch {
		case !ready:
			value.Error = "HA runtime is not ready"
		case !ok:
			value.Error = "source entity is missing: " + binding.readID
		case entity.SourceError != "":
			value.Error = entity.SourceError
			value.ErrorCode = entity.SourceErrorCode
		case entity.State == "unknown" && binding.spec.Kind == "event":
			value.Error = "尚未接收到按鍵事件"
			value.ErrorCode = "awaiting_event"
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
		if !value.Available && ready && ok && binding.inferUnavailable != nil {
			value.Value, value.Inferred = binding.inferUnavailable(entity)
			value.Available = value.Inferred
		}
		value.UpdatedAt = entity.UpdatedAt
		out = append(out, value)
	}
	return out
}
func (d *haResolved) Execute(ctx context.Context, command Command) error {
	h := d.source
	h.mu.RLock()
	suspended := h.suspended
	h.mu.RUnlock()
	if suspended || !h.backend.Ready() {
		return failure("not_ready", "HA runtime is not ready")
	}
	for _, b := range d.compiled.capabilities {
		if b.spec.ID != command.Capability {
			continue
		}
		if b.write == nil {
			return failure("read_only", "%s is read-only", command.Capability)
		}
		h.mu.RLock()
		entity, ok := h.entities[b.writeID]
		h.mu.RUnlock()
		if !ok || entity.SourceError != "" || !writableSource(entity) || b.canWrite != nil && !b.canWrite(entity) {
			return failure("source_unavailable", "%s/%s control source is unavailable", d.compiled.definition.ID, command.Capability)
		}
		action, err := b.write(entity, command.Value)
		if err != nil {
			return failure("invalid_value", "%s: %v", command.Capability, err)
		}
		if err = h.backend.Invoke(ctx, action); err != nil {
			return failure("backend_error", "%s/%s: %v", d.compiled.definition.ID, command.Capability, err)
		}
		return nil
	}
	return failure("unknown_capability", "unknown HA capability %q", command.Capability)
}

// These compatibility methods address only the HA source, never other sources.
func (r *Runtime) Update(e Entity) {
	if r.ha != nil {
		r.ha.update(e)
	}
}
func (r *Runtime) Remove(id string) {
	if r.ha == nil {
		return
	}
	r.ha.mu.Lock()
	delete(r.ha.entities, id)
	r.ha.mu.Unlock()
	r.Changed()
}
func (r *Runtime) Suspend() {
	if r.ha == nil {
		return
	}
	r.ha.mu.Lock()
	r.ha.suspended = true
	r.ha.entities = map[string]Entity{}
	r.ha.mu.Unlock()
	r.Changed()
}
func (h *haSource) merge(e Entity) {
	old, exists := h.entities[e.ID]
	if exists {
		before, e1 := time.Parse(time.RFC3339Nano, old.UpdatedAt)
		after, e2 := time.Parse(time.RFC3339Nano, e.UpdatedAt)
		if e1 == nil && e2 == nil && before.After(after) {
			return
		}
	}
	h.entities[e.ID] = e
}
func (h *haSource) update(e Entity) {
	h.mu.Lock()
	previous := h.entities[e.ID]
	h.merge(e)
	current := h.entities[e.ID]
	var events []DeviceEvent
	if !h.suspended && current.UpdatedAt == e.UpdatedAt && current.State == e.State && e.State != previous.State && online(e) && e.Attributes["event_type"] != nil {
		for _, d := range h.active {
			for _, b := range d.compiled.capabilities {
				if b.eventValue != nil && b.readID == e.ID && b.eventType == e.Attributes["event_type"] {
					events = append(events, DeviceEvent{DeviceID: d.compiled.definition.ID, Capability: b.spec.ID, Value: *b.eventValue, Timestamp: e.State})
				}
			}
		}
	}
	h.mu.Unlock()
	for _, event := range events {
		h.observer.Event(event)
	}
	h.observer.Changed()
}
