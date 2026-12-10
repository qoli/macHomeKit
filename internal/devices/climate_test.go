package devices

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func dehumidifierFixture() (*testBackend, Definition) {
	b := &testBackend{ready: true, inventory: Inventory{Entities: []Entity{
		{ID: "climate.ac", State: "dry", Attributes: map[string]any{
			"temperature_unit": "°C", "current_temperature": float64(24.4), "temperature": float64(26),
			"min_temp": float64(16), "max_temp": float64(31), "target_temp_step": float64(0.5),
			"hvac_modes": []any{"cool", "dry", "fan_only", "heat", "off"}, "hvac_action": "drying",
			"supported_features": float64(429), "humidity": float64(55), "min_humidity": float64(30), "max_humidity": float64(80), "target_humidity_step": float64(5),
		}},
		{ID: "sensor.humidity", State: "87", Attributes: map[string]any{"unit_of_measurement": "%"}},
	}, Services: map[string][]string{"climate": {"turn_on", "turn_off", "set_hvac_mode", "set_temperature", "set_humidity"}}}}
	d := Definition{SchemaVersion: 1, Devices: []DeviceDefinition{{ID: "ac", Name: "AC", Profile: "climate.v1", Features: []string{"dehumidifier"}, HomeKit: Publication{Mode: "bridge"}, Bindings: map[string]Binding{
		"climate": {EntityRef: EntityRef{EntityID: "climate.ac"}}, "humidity": {EntityRef: EntityRef{EntityID: "sensor.humidity"}},
	}}}}
	return b, d
}

func TestClimateDehumidifierObservationsCommandsAndAvailability(t *testing.T) {
	b, d := dehumidifierFixture()
	r, set := activated(t, b, d)
	read := func(id string) Value {
		t.Helper()
		s, err := r.Get("ac")
		if err != nil {
			t.Fatal(err)
		}
		c, ok := s.Capability(id)
		if !ok {
			t.Fatal("missing", id)
		}
		return c
	}
	if read("mode").Value != "dry" || read("activity").Value != "drying" || read("humidity").Value != float64(87) || read("target_humidity").Value != float64(55) {
		t.Fatal("dehumidifier did not retain distinct source observations")
	}
	if len(read("mode").Options) != 4 || *read("target_humidity").Min != 30 || *read("target_humidity").Max != 80 || *read("target_humidity").Step != 5 {
		t.Fatal("unsupported modes or incorrect humidity range")
	}
	for _, c := range []Command{{"mode", "dry"}, {"target_humidity", float64(60)}} {
		if _, err := set.Execute(context.Background(), "ac", c); err != nil {
			t.Fatal(err)
		}
	}
	if b.actions[0].Service != "set_hvac_mode" || b.actions[0].Data["hvac_mode"] != "dry" || b.actions[1].Service != "set_humidity" || b.actions[1].Data["humidity"] != float64(60) || read("target_humidity").Value != float64(55) {
		t.Fatal("commands did not use native actions or fabricated an observation")
	}
	_, err := set.Execute(context.Background(), "ac", Command{"mode", "fan_only"})
	code(t, err, "invalid_value")
	_, err = set.Execute(context.Background(), "ac", Command{"target_humidity", float64(90)})
	code(t, err, "invalid_value")
	e := b.inventory.Entities[0]
	delete(e.Attributes, "humidity")
	r.Update(e)
	if read("target_humidity").Available || read("target_humidity").Value != nil || !read("mode").Available {
		t.Fatal("missing target humidity became zero or hid another capability")
	}
	e.Attributes["humidity"] = float64(0)
	r.Update(e)
	if !read("target_humidity").Available || read("target_humidity").Value != float64(0) {
		t.Fatal("observed zero was discarded")
	}
	r.Update(Entity{ID: "sensor.humidity", State: "unavailable"})
	if read("humidity").Available || !read("mode").Available || !read("target_humidity").CanWrite {
		t.Fatal("humidity failure disabled unrelated controls")
	}
	e.State = "unavailable"
	r.Update(e)
	if read("mode").Available || read("mode").CanWrite {
		t.Fatal("offline climate still available")
	}
}

func TestClimateDehumidifierValidatesActualCapabilities(t *testing.T) {
	for _, missing := range []string{"humidity binding", "dry", "off", "range", "set_humidity"} {
		t.Run(missing, func(t *testing.T) {
			b, d := dehumidifierFixture()
			switch missing {
			case "humidity binding":
				delete(d.Devices[0].Bindings, "humidity")
			case "dry", "off":
				modes := []any{"cool", "heat"}
				if missing == "dry" {
					modes = append(modes, "off")
				} else {
					modes = append(modes, "dry")
				}
				b.inventory.Entities[0].Attributes["hvac_modes"] = modes
			case "range":
				delete(b.inventory.Entities[0].Attributes, "min_humidity")
			case "set_humidity":
				b.inventory.Services["climate"] = []string{"turn_on", "turn_off", "set_hvac_mode", "set_temperature"}
			}
			if _, err := New(b).Prepare(context.Background(), d); err == nil {
				t.Fatal("accepted missing", missing)
			}
			if len(b.actions) != 0 {
				t.Fatal("validation controlled the device")
			}
		})
	}
	b, d := dehumidifierFixture()
	b.inventory.Entities[0].Attributes["supported_features"] = float64(425)
	_, set := activated(t, b, d)
	s, _ := set.Get("ac")
	if _, ok := s.Capability("target_humidity"); ok {
		t.Fatal("invented unsupported target humidity")
	}
}

func TestClimateDehumidifierRestoresContractWithoutHumidityReadings(t *testing.T) {
	b, d := dehumidifierFixture()
	_, set := activated(t, b, d)
	dir := t.TempDir()
	if err := set.SaveContract(dir); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(ContractPath(dir, d))
	if err != nil {
		t.Fatal(err)
	}
	var contract any
	if err := json.Unmarshal(raw, &contract); err != nil || strings.Contains(string(raw), `"humidity": 55`) {
		t.Fatal("invalid contract or persisted reading", err)
	}
	b.ready = false
	restarted := New(b)
	restored, err := restarted.Restore(dir, d)
	if err != nil {
		t.Fatal(err)
	}
	if !set.SameContract(restored) {
		t.Fatal("restart lost target humidity range/step")
	}
	restarted.Activate(restored)
	s, _ := restarted.Get("ac")
	for _, c := range s.Capabilities {
		if c.Available || c.Value != nil || c.CanWrite {
			t.Fatal("restart reused cached observations", c.ID)
		}
	}
}

func TestPythonClimateDehumidifierUsesTypedBindings(t *testing.T) {
	_, fixture := dehumidifierFixture()
	n, d := pythonFixture()
	d.Profile, d.Features = "climate.v1", []string{"dehumidifier"}
	d.Bindings = map[string]Binding{}
	capabilities := []Capability{
		{ID: "power", Label: "Power", Kind: "boolean", Writable: true},
		{ID: "mode", Label: "Mode", Kind: "enum", Writable: true, Options: []string{"off", "cool", "dry"}},
		{ID: "activity", Label: "Activity", Kind: "enum", Options: []string{"off", "cooling", "drying"}},
		{ID: "temperature", Label: "Temperature", Kind: "number", Unit: "°C"},
		{ID: "target_temperature", Label: "Target temperature", Kind: "number", Writable: true, Unit: "°C", Min: ptr(16), Max: ptr(31)},
		{ID: "humidity", Label: "Humidity", Kind: "number", Unit: "%"},
		{ID: "target_humidity", Label: "Target humidity", Kind: "number", Writable: true, Unit: "%", Min: ptr(30), Max: ptr(80)},
	}
	for _, c := range capabilities {
		d.Bindings[c.ID] = Binding{Capability: c.ID}
	}
	fixture.Devices = []DeviceDefinition{d}
	if err := fixture.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := compilePython(d, NativeDescription{Capabilities: capabilities}, n); err != nil {
		t.Fatal(err)
	}
	d.Features = nil
	delete(d.Bindings, "target_humidity")
	if _, err := compilePython(d, NativeDescription{Capabilities: capabilities}, n); err == nil {
		t.Fatal("dry exposed without explicit feature")
	}
}
