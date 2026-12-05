package devices

import (
	"context"
	"encoding/json"
	"testing"
)

func TestPythonPurifierKeepsObservedPowerAndOptionalCapabilitiesIndependent(t *testing.T) {
	n, d := pythonFixture()
	d.Profile = "air_purifier.v1"
	d.Features = []string{"speed", "automatic"}
	d.Bindings["speed"] = Binding{Capability: "gear"}
	d.Bindings["automatic"] = Binding{Capability: "auto"}
	n.description.Capabilities = append(n.description.Capabilities,
		Capability{ID: "gear", Label: "Speed", Kind: "number", Unit: "%", Writable: true, Min: ptr(0), Max: ptr(100), Step: ptr(100.0 / 9)},
		Capability{ID: "auto", Label: "Automatic", Kind: "boolean", Writable: true})
	n.state.Values["gear"] = Observation{Available: false, CanWrite: true, Error: "missing speed", UpdatedAt: "2026-12-05T00:00:00Z"}
	n.state.Values["auto"] = Observation{Available: true, CanWrite: true, Value: false, UpdatedAt: "2026-12-05T00:00:00Z"}
	definition := Definition{SchemaVersion: 1, Devices: []DeviceDefinition{d}}
	encoded, _ := json.Marshal(definition)
	if _, err := Parse(encoded); err != nil {
		t.Fatal(err)
	}
	r := New(nil)
	r.RegisterSource("python", &PythonSource{Backend: n})
	set, err := r.Prepare(context.Background(), definition)
	if err != nil {
		t.Fatal(err)
	}
	r.Activate(set)
	if _, err := r.Execute(context.Background(), d.ID, Command{"power", true}); err != nil {
		t.Fatal(err)
	}
	s, _ := r.Get(d.ID)
	power, _ := s.Capability("power")
	speed, _ := s.Capability("speed")
	auto, _ := s.Capability("automatic")
	if !power.Available || power.Value != false || power.Inferred || speed.Available || speed.Value != nil || !speed.CanWrite || auto.Value != false {
		t.Fatal("purifier fabricated a reading or coupled capability availability", s)
	}
	if len(n.commands) != 1 || n.commands[0].Capability != "relay" {
		t.Fatal("purifier command did not reach its typed source", n.commands)
	}
	// A manual-only device cannot acquire a writable automatic mode from JSON.
	d.Features = []string{"speed"}
	if err := (Definition{SchemaVersion: 1, Devices: []DeviceDefinition{d}}).Validate(); err == nil {
		t.Fatal("accepted an undeclared automatic-mode binding")
	}
	delete(d.Bindings, "automatic")
	if err := (Definition{SchemaVersion: 1, Devices: []DeviceDefinition{d}}).Validate(); err != nil {
		t.Fatal(err)
	}
	d.Source = nil
	if err := (Definition{SchemaVersion: 1, Devices: []DeviceDefinition{d}}).Validate(); err == nil {
		t.Fatal("accepted an unsupported HA purifier source")
	}
}
