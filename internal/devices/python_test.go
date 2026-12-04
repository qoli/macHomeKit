package devices

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

type nativeFixture struct {
	description   NativeDescription
	state         NativeState
	commands      []Command
	observer      Observer
	describeError error
}

func (n *nativeFixture) Describe(SourceReference) (NativeDescription, error) {
	return n.description, n.describeError
}
func (n *nativeFixture) State(string) NativeState { return n.state }
func (n *nativeFixture) Invoke(_ context.Context, _ string, c Command) error {
	n.commands = append(n.commands, c)
	return nil
}
func (n *nativeFixture) Reconcile(context.Context, []DeviceDefinition) error { return nil }
func (n *nativeFixture) Bind(o Observer)                                     { n.observer = o }
func pythonFixture() (*nativeFixture, DeviceDefinition) {
	n := &nativeFixture{description: NativeDescription{Capabilities: []Capability{{ID: "relay", Label: "Relay", Kind: "boolean", Writable: true}}}, state: NativeState{Ready: true, Values: map[string]Observation{"relay": {Available: true, CanWrite: true, Value: false, UpdatedAt: "2026-12-04T00:00:00Z"}}}}
	d := DeviceDefinition{ID: "native", Name: "Native", Profile: "switch.v1", HomeKit: Publication{Mode: "bridge"}, Source: &SourceReference{Type: "python", Adapter: "example", Revision: strings.Repeat("a", 64), DeviceKey: "physical-1", ConfigRef: "native"}, Bindings: map[string]Binding{"power": {Capability: "relay"}}}
	return n, d
}
func TestPythonAndHAHaveIndependentObservationsAndLifecycle(t *testing.T) {
	b, definition := fanFixture()
	n, native := pythonFixture()
	definition.Devices = append(definition.Devices, native)
	r := New(b)
	r.RegisterSource("python", &PythonSource{Backend: n})
	set, err := r.Prepare(context.Background(), definition)
	if err != nil {
		t.Fatal(err)
	}
	r.Activate(set)
	if _, err = r.Execute(context.Background(), "native", Command{"power", true}); err != nil {
		t.Fatal(err)
	}
	s, _ := r.Get("native")
	v, _ := s.Capability("power")
	if v.Value != false || len(n.commands) != 1 || len(b.actions) != 0 {
		t.Fatal("command invented an observation or reached HA")
	}
	r.Suspend()
	b.ready = false
	s, _ = r.Get("native")
	v, _ = s.Capability("power")
	if !v.Available || !v.CanWrite || v.Value != false {
		t.Fatal("HA stop disabled native source")
	}
	if _, err = r.Execute(context.Background(), "native", Command{"power", false}); err != nil {
		t.Fatal(err)
	}
	s, _ = r.Get("room-fan")
	v, _ = s.Capability("power")
	if v.Available || v.CanWrite {
		t.Fatal("HA observations survived stop")
	}
	n.state = NativeState{Error: "worker exited"}
	n.observer.Changed()
	b.ready = true
	fresh, err := r.Prepare(context.Background(), definition)
	if err != nil {
		t.Fatal(err)
	}
	r.Activate(fresh)
	if !capValue(t, r, "power").Available {
		t.Fatal("native failure disabled HA")
	}
	s, _ = r.Get("native")
	v, _ = s.Capability("power")
	if v.Available || v.Value != nil || v.Error != "worker exited" {
		t.Fatal("native failure fabricated a reading")
	}
}

func TestExplicitInferenceIsVisibleAndCommandsDoNotCreateIt(t *testing.T) {
	n, def := pythonFixture()
	o := n.state.Values["relay"]
	o.Inferred = true
	o.Error = "no new reading; retained approved shutdown inference"
	n.state.Values["relay"] = o
	if err := ValidateObservation(n.description.Capabilities[0], o); err != nil {
		t.Fatal(err)
	}
	r := New(nil)
	r.RegisterSource("python", &PythonSource{Backend: n})
	set, err := r.Prepare(context.Background(), Definition{SchemaVersion: SchemaVersion, Devices: []DeviceDefinition{def}})
	if err != nil {
		t.Fatal(err)
	}
	r.Activate(set)
	if _, err = r.Execute(context.Background(), def.ID, Command{"power", true}); err != nil {
		t.Fatal(err)
	}
	s, _ := r.Get(def.ID)
	v, _ := s.Capability("power")
	if !v.Available || !v.CanWrite || !v.Inferred || v.Value != false || v.Error != o.Error || v.UpdatedAt != o.UpdatedAt {
		t.Fatal("inference lost provenance, timestamp, value or commandability", v)
	}
	o.Inferred = false
	if err = ValidateObservation(n.description.Capabilities[0], o); err == nil {
		t.Fatal("a normal observation hid a read error")
	}
	n.state.Values["relay"] = Observation{Available: true, CanWrite: true, Value: true, UpdatedAt: "2026-12-04T01:00:00Z"}
	s, _ = r.Get(def.ID)
	v, _ = s.Capability("power")
	if !v.Available || v.Inferred || v.Value != true || v.Error != "" {
		t.Fatal("new real state did not replace inference", v)
	}
}
func TestApprovedContractRestoresWithoutHAAndContainsNoReadings(t *testing.T) {
	b, d := fanFixture()
	n, native := pythonFixture()
	d.Devices = append(d.Devices, native)
	r := New(b)
	r.RegisterSource("python", &PythonSource{Backend: n})
	set, err := r.Prepare(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err = set.SaveContract(dir); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(ContractPath(dir, d))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"percentage"`) || strings.Contains(string(raw), `"hs_color"`) || strings.Contains(string(raw), `"last_updated": "2026`) {
		t.Fatal("approved contract contains live readings")
	}
	b.ready = false
	n.state = NativeState{Values: map[string]Observation{}}
	n.describeError = errors.New("installed Python code is missing")
	restarted := New(b)
	restarted.RegisterSource("python", &PythonSource{Backend: n})
	restored, err := restarted.Restore(dir, d)
	if err != nil {
		t.Fatal(err)
	}
	restarted.Activate(restored)
	if !set.SameContract(restored) {
		t.Fatal("restored contract changed publication")
	}
	list, _ := restarted.List()
	for _, device := range list {
		for _, c := range device.Capabilities {
			if c.Available || c.Value != nil || c.CanWrite {
				t.Fatal("restart restored cached observations")
			}
		}
	}
	b.ready = true
	fresh, err := restarted.RefreshSource(context.Background(), "ha")
	if err != nil {
		t.Fatal("broken Python install blocked HA refresh", err)
	}
	restarted.Activate(fresh)
	if !capValue(t, restarted, "power").Available {
		t.Fatal("fresh HA source unavailable")
	}
	d.Devices[0].Name = "Changed"
	if _, err = restarted.Restore(dir, d); !os.IsNotExist(err) {
		t.Fatal("loaded a contract from another revision", err)
	}
}

func TestPythonTelevisionFeatureOrderDoesNotChangeWriteContract(t *testing.T) {
	for _, features := range [][]string{{"volume", "volume_set"}, {"volume_set", "volume"}} {
		roles := nativeProfileRoles(DeviceDefinition{Profile: "television.v1", Features: features})
		if !roles["volume"].writable {
			t.Fatal("feature order removed supported command")
		}
	}
}

func TestHARestartKeepsApprovedFanStepSeparateFromObservations(t *testing.T) {
	b, d := fanFixture()
	r := New(b)
	approved, err := r.Prepare(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	r.Activate(approved)
	r.Suspend()
	delete(b.inventory.Entities[0].Attributes, "percentage_step")
	delete(b.inventory.Entities[0].Attributes, "percentage")
	fresh, err := r.RefreshSource(context.Background(), "ha")
	if err != nil {
		t.Fatal(err)
	}
	if !approved.SameContract(fresh) {
		t.Fatal("temporarily absent optional step changed approved contract", approved.ContractChanges(fresh))
	}
	r.Activate(fresh)
	if !capValue(t, r, "power").Available {
		t.Fatal("missing optional metadata disabled motor")
	}
	speed := capValue(t, r, "speed")
	if speed.Available || speed.Value != nil || speed.Step == nil || *speed.Step != 25 {
		t.Fatal("step metadata became a fabricated speed reading", speed)
	}
	if _, ok := b.inventory.Entities[0].Attributes["percentage_step"]; ok {
		t.Fatal("retained metadata altered the actual inventory")
	}
}
func TestPythonBindingValidationAndOrderedEvents(t *testing.T) {
	n, d := pythonFixture()
	d.Profile = "accessory.v1"
	d.Bindings = map[string]Binding{}
	n.description.Capabilities = append(n.description.Capabilities, Capability{ID: "click", Label: "Click", Kind: "event"})
	d.Services = []ServiceDefinition{{ID: "button", Name: "Button", Type: "stateless_switch", Bindings: map[string]Binding{"single": {Capability: "click"}}}}
	r := New(nil)
	r.RegisterSource("python", &PythonSource{Backend: n})
	set, err := r.Prepare(context.Background(), Definition{SchemaVersion: SchemaVersion, Devices: []DeviceDefinition{d}})
	if err != nil {
		t.Fatal(err)
	}
	r.Activate(set)
	events, cancel := set.SubscribeEvents()
	defer cancel()
	for i := 0; i < 100; i++ {
		n.observer.Event(DeviceEvent{DeviceID: d.ID, Capability: "click", Value: 0, Timestamp: time.Unix(int64(i), 0).UTC().Format(time.RFC3339Nano), SourceKey: SourceKey(*d.Source)})
	}
	other := 1
	n.state.Values["click"] = Observation{Available: true, Value: "2026-12-04T01:00:00Z", UpdatedAt: "2026-12-04T01:00:00Z", EventValue: &other}
	snapshot, _ := r.Get(d.ID)
	button, _ := snapshot.Capability("button.single")
	if button.Available || button.Value != nil {
		t.Fatal("double click invented a single-click observation")
	}
	for i := 0; i < 100; i++ {
		select {
		case event := <-events:
			if event.Capability != "button.single" || event.Timestamp != time.Unix(int64(i), 0).UTC().Format(time.RFC3339Nano) {
				t.Fatal("reordered event", event)
			}
		case <-time.After(time.Second):
			t.Fatal("dropped button event", i)
		}
	}
	n.observer.Event(DeviceEvent{DeviceID: d.ID, Capability: "click", Value: 0, Timestamp: "2026-12-04T01:00:00Z", SourceKey: "old worker"})
	select {
	case event := <-events:
		t.Fatal("old worker emitted event", event)
	default:
	}
	bad := d
	bad.Services[0].Bindings = map[string]Binding{"single": {EntityRef: EntityRef{EntityID: "event.fake"}}}
	if (Definition{SchemaVersion: SchemaVersion, Devices: []DeviceDefinition{bad}}).Validate() == nil {
		t.Fatal("Python accepted HA bindings")
	}
	raw, _ := json.Marshal(bad)
	if !strings.Contains(string(raw), "source") {
		t.Fatal("source reference lost")
	}
}
