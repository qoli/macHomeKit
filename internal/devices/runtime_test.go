package devices

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
)

type testBackend struct {
	mu          sync.Mutex
	inventory   Inventory
	ready       bool
	actions     []Action
	actionError error
}

func (b *testBackend) Ready() bool                                  { b.mu.Lock(); defer b.mu.Unlock(); return b.ready }
func (b *testBackend) Inventory(context.Context) (Inventory, error) { return b.inventory, nil }
func (b *testBackend) Invoke(_ context.Context, a Action) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.actions = append(b.actions, a)
	return b.actionError
}
func fanFixture() (*testBackend, Definition) {
	b := &testBackend{ready: true, inventory: Inventory{Entities: []Entity{
		{ID: "fan.motor", State: "on", Attributes: map[string]any{"supported_features": float64(3), "percentage": float64(50), "percentage_step": float64(25), "oscillating": true}},
		{ID: "sensor.temp", State: "24.5", Attributes: map[string]any{"unit_of_measurement": "°C"}},
		{ID: "sensor.hum", State: "60", Attributes: map[string]any{"unit_of_measurement": "%"}},
		{ID: "switch.lock", State: "off"}, {ID: "binary_sensor.lock", State: "on"},
	}, Registry: Registry{Entities: []RegistryEntity{{ID: "registry-motor", EntityID: "fan.motor", UniqueID: "stable-motor", Platform: "xiaomi_home"}}}, Services: map[string][]string{"fan": {"turn_on", "turn_off", "set_percentage", "oscillate"}, "switch": {"turn_on", "turn_off"}}}}
	d := Definition{SchemaVersion: 1, Devices: []DeviceDefinition{{ID: "room-fan", Name: "Room fan", Profile: "fan.v1", Features: []string{"speed", "oscillation"}, HomeKit: Publication{Mode: "bridge"}, Bindings: map[string]Binding{
		"fan":         {EntityRef: EntityRef{EntityID: "fan.motor", RegistryID: "registry-motor", UniqueID: "stable-motor", Platform: "xiaomi_home"}},
		"temperature": {EntityRef: EntityRef{EntityID: "sensor.temp"}}, "humidity": {EntityRef: EntityRef{EntityID: "sensor.hum"}},
		"controls_locked": {EntityRef: EntityRef{EntityID: "switch.lock"}, Read: &EntityRef{EntityID: "binary_sensor.lock"}},
	}}}}
	return b, d
}
func activated(t *testing.T, b *testBackend, d Definition) (*Runtime, *Set) {
	t.Helper()
	r := New(b)
	set, err := r.Prepare(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	r.Activate(set)
	return r, set
}
func capValue(t *testing.T, p Protocol, id string) Value {
	t.Helper()
	s, err := p.Get("room-fan")
	if err != nil {
		t.Fatal(err)
	}
	c, ok := s.Capability(id)
	if !ok {
		t.Fatalf("missing %s", id)
	}
	return c
}
func code(t *testing.T, err error, want string) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Code != want {
		t.Fatalf("got %v; expected code %s", err, want)
	}
}

func TestAggregateSeparatesCommandsFromObservedState(t *testing.T) {
	b, d := fanFixture()
	r, set := activated(t, b, d)
	if c := capValue(t, set, "temperature"); !c.Available || c.Value != 24.5 || c.Writable {
		t.Fatalf("temperature: %+v", c)
	}
	if c := capValue(t, set, "controls_locked"); c.Value != true {
		t.Fatalf("must read actual binary sensor: %+v", c)
	}
	changes, cancel := r.Subscribe()
	defer cancel()
	receipt, err := set.Execute(context.Background(), "room-fan", Command{"speed", float64(75)})
	if err != nil || receipt.Status != "accepted" {
		t.Fatalf("receipt %v, %v", receipt, err)
	}
	if len(b.actions) != 1 || b.actions[0].Domain != "fan" || b.actions[0].Service != "set_percentage" || b.actions[0].Data["percentage"] != float64(75) {
		t.Fatalf("action: %+v", b.actions)
	}
	if capValue(t, r, "speed").Value != float64(50) {
		t.Fatal("command invented an observation")
	}
	select {
	case <-changes:
		t.Fatal("command emitted a state change")
	default:
	}
	r.Update(Entity{ID: "fan.motor", State: "on", Attributes: map[string]any{"percentage": float64(75), "oscillating": true}})
	<-changes
	if capValue(t, r, "speed").Value != float64(75) {
		t.Fatal("HA observation was not applied")
	}
	_, err = set.Execute(context.Background(), "room-fan", Command{"controls_locked", false})
	if err != nil {
		t.Fatal(err)
	}
	if b.actions[1].Target["entity_id"] != "switch.lock" || b.actions[1].Service != "turn_off" {
		t.Fatalf("lock writes wrong source: %+v", b.actions[1])
	}
	if capValue(t, r, "controls_locked").Value != true {
		t.Fatal("write source overwrote read source")
	}
}

func TestAuxiliaryFailureDoesNotDisablePrimaryControl(t *testing.T) {
	b, d := fanFixture()
	r, _ := activated(t, b, d)
	for _, state := range []string{"unavailable", "unknown", "40-70"} {
		r.Update(Entity{ID: "sensor.hum", State: state})
		c := capValue(t, r, "humidity")
		if c.Available || c.Value != nil || c.Error == "" {
			t.Fatalf("invented humidity: %+v", c)
		}
		if !capValue(t, r, "power").Available || !capValue(t, r, "power").CanWrite {
			t.Fatal("auxiliary failure disabled motor")
		}
	}
	r.Update(Entity{ID: "sensor.temp", State: "0"})
	if c := capValue(t, r, "temperature"); !c.Available || c.Value != float64(0) {
		t.Fatal("real zero was lost")
	}
	r.Remove("sensor.temp")
	if capValue(t, r, "temperature").Available {
		t.Fatal("removed source still available")
	}
	b.mu.Lock()
	b.ready = false
	b.mu.Unlock()
	r.Changed()
	if c := capValue(t, r, "power"); c.Available || c.CanWrite {
		t.Fatal("offline runtime still controls devices")
	}
	_, err := r.Execute(context.Background(), "room-fan", Command{"power", false})
	code(t, err, "not_ready")
}

func TestRejectedCommandsDoNotReachHA(t *testing.T) {
	b, d := fanFixture()
	r, _ := activated(t, b, d)
	for _, tc := range []struct {
		command Command
		want    string
	}{{Command{"temperature", float64(25)}, "read_only"}, {Command{"speed", float64(101)}, "invalid_value"}, {Command{"speed", "75"}, "invalid_value"}, {Command{"power", nil}, "invalid_value"}, {Command{"absent", true}, "unknown_capability"}} {
		_, err := r.Execute(context.Background(), "room-fan", tc.command)
		code(t, err, tc.want)
	}
	if len(b.actions) != 0 {
		t.Fatal("validation invoked HA")
	}
	b.actionError = errors.New("upstream device rejected command")
	_, err := r.Execute(context.Background(), "room-fan", Command{"power", false})
	code(t, err, "backend_error")
	if !strings.Contains(err.Error(), b.actionError.Error()) || len(b.actions) != 1 {
		t.Fatal("error hidden or command retried")
	}
}

func TestRegistryIdentitySurvivesRenameAndRejectsReplacement(t *testing.T) {
	b, d := fanFixture()
	b.inventory.Entities[0].ID = "fan.renamed"
	b.inventory.Registry.Entities[0].EntityID = "fan.renamed"
	_, set := activated(t, b, d)
	_, err := set.Execute(context.Background(), "room-fan", Command{"power", false})
	if err != nil {
		t.Fatal(err)
	}
	if b.actions[0].Target["entity_id"] != "fan.renamed" {
		t.Fatal("stale entity name used")
	}
	b.inventory.Registry.Entities[0].UniqueID = "replacement"
	_, err = New(b).Prepare(context.Background(), d)
	code(t, err, "invalid_definition")
	b.inventory.Registry.Entities = nil
	_, err = New(b).Prepare(context.Background(), d)
	code(t, err, "invalid_definition")
}

func TestDefinitionMustMatchCapabilitiesAndRegisteredActions(t *testing.T) {
	for _, mutate := range []func(*testBackend){func(b *testBackend) { b.inventory.Entities[0].Attributes["supported_features"] = float64(0) }, func(b *testBackend) { b.inventory.Services["fan"] = []string{"turn_on", "turn_off"} }} {
		b, d := fanFixture()
		mutate(b)
		_, err := New(b).Prepare(context.Background(), d)
		code(t, err, "invalid_definition")
		if len(b.actions) != 0 {
			t.Fatal("prepare controlled a device")
		}
	}
}

func TestClimateConvertsUnitsAndDoesNotInventUnsupportedModes(t *testing.T) {
	b := &testBackend{ready: true, inventory: Inventory{Entities: []Entity{{ID: "climate.ac", State: "cool", Attributes: map[string]any{"temperature_unit": "°F", "current_temperature": float64(68), "temperature": float64(77), "min_temp": float64(50), "max_temp": float64(86), "target_temp_step": float64(1.8), "hvac_modes": []any{"off", "cool", "dry", "fan_only"}, "hvac_action": "cooling"}}}, Services: map[string][]string{"climate": {"turn_on", "turn_off", "set_hvac_mode", "set_temperature"}}}}
	d := Definition{SchemaVersion: 1, Devices: []DeviceDefinition{{ID: "ac", Name: "AC", Profile: "climate.v1", HomeKit: Publication{Mode: "bridge"}, Bindings: map[string]Binding{"climate": {EntityRef: EntityRef{EntityID: "climate.ac"}}}}}}
	r, set := activated(t, b, d)
	s, _ := set.Get("ac")
	temp, _ := s.Capability("temperature")
	target, _ := s.Capability("target_temperature")
	mode, _ := s.Capability("mode")
	if temp.Value != float64(20) || target.Value != float64(25) || *target.Min != 10 || *target.Max != 30 || len(mode.Options) != 2 {
		t.Fatalf("wrong climate snapshot: %+v", s)
	}
	_, err := set.Execute(context.Background(), "ac", Command{"target_temperature", float64(20)})
	if err != nil {
		t.Fatal(err)
	}
	if b.actions[0].Data["temperature"] != float64(68) {
		t.Fatal("did not convert command back to Fahrenheit")
	}
	_, err = set.Execute(context.Background(), "ac", Command{"mode", "dry"})
	code(t, err, "invalid_value")
	e := b.inventory.Entities[0]
	e.State = "dry"
	r.Update(e)
	s, _ = r.Get("ac")
	mode, _ = s.Capability("mode")
	if mode.Available || mode.Value != nil {
		t.Fatal("dry mode was disguised as a supported thermostat mode")
	}
}

func TestInventoryCannotOverwriteNewerObservedState(t *testing.T) {
	b, d := fanFixture()
	r := New(b)
	e := b.inventory.Entities[0]
	e.UpdatedAt = "2026-12-04T01:00:02Z"
	e.State = "off"
	r.Update(e)
	b.inventory.Entities[0].UpdatedAt = "2026-12-04T01:00:01Z"
	set, err := r.Prepare(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	r.Activate(set)
	if capValue(t, r, "power").Value != false {
		t.Fatal("older inventory overwrote newer event")
	}
}

func TestParseIsStrictAndExplicitlyEmptyIsValid(t *testing.T) {
	for _, raw := range []string{`{"schema_version":1,"devices":null}`, `{"schema_version":2,"devices":[]}`, `{"schema_version":1,"devices":[],"extra":true}`, `{"schema_version":1,"devices":[]} {}`} {
		_, err := Parse([]byte(raw))
		if err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	if _, err := Parse([]byte(`{"schema_version":1,"devices":[]}`)); err != nil {
		t.Fatal(err)
	}
	_, d := fanFixture()
	d.Devices = append(d.Devices, d.Devices[0])
	if d.Validate() == nil {
		t.Fatal("duplicate logical ID accepted")
	}
	var schema map[string]any
	if err := json.Unmarshal(Schema, &schema); err != nil {
		t.Fatal(err)
	}
}
