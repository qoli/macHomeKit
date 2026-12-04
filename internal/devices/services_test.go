package devices

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func compositionFixture() (*testBackend, Definition) {
	b := &testBackend{ready: true, inventory: Inventory{Entities: []Entity{
		{ID: "light.rgb", State: "on", Attributes: map[string]any{"supported_color_modes": []any{"rgb", "color_temp"}, "brightness": float64(128), "hs_color": []any{float64(120), float64(40)}, "color_temp_kelvin": nil, "min_color_temp_kelvin": float64(1700), "max_color_temp_kelvin": float64(6500)}},
		{ID: "switch.relay", State: "on"}, {ID: "sensor.watts", State: "3", Attributes: map[string]any{"unit_of_measurement": "W"}},
		{ID: "sensor.battery", State: "10", Attributes: map[string]any{"unit_of_measurement": "%"}},
		{ID: "binary_sensor.motion", State: "off"}, {ID: "button.action", State: "unknown"},
		{ID: "select.mode", State: "unknown", Attributes: map[string]any{"options": []any{"A", "B"}}},
		{ID: "event.click", State: "2026-12-04T00:00:00Z", UpdatedAt: "2026-12-04T00:00:00Z", Attributes: map[string]any{"event_types": []any{"Click"}, "event_type": "Click"}},
	}, Services: map[string][]string{"light": {"turn_on", "turn_off"}, "switch": {"turn_on", "turn_off"}, "button": {"press"}, "select": {"select_option"}}}}
	binding := func(id string) map[string]Binding {
		return map[string]Binding{"value": {EntityRef: EntityRef{EntityID: id}}}
	}
	outlet := binding("switch.relay")
	outlet["in_use"] = Binding{EntityRef: EntityRef{EntityID: "sensor.watts"}}
	b.inventory.Entities = append(b.inventory.Entities, Entity{ID: "light.white", State: "on", Attributes: map[string]any{"supported_color_modes": []any{"color_temp"}, "color_temp_kelvin": nil, "min_color_temp_kelvin": float64(1700), "max_color_temp_kelvin": float64(6500)}})
	d := Definition{SchemaVersion: 1, Devices: []DeviceDefinition{{ID: "combined", Name: "Combined", Profile: "accessory.v1", HomeKit: Publication{Mode: "bridge"}, Bindings: map[string]Binding{}, Services: []ServiceDefinition{
		{ID: "lamp", Name: "Lamp", Type: "light", Features: []string{"brightness", "color"}, Bindings: binding("light.rgb")},
		{ID: "outlet", Name: "Outlet", Type: "outlet", Bindings: outlet},
		{ID: "battery", Name: "Battery", Type: "battery", LowBatteryThreshold: ptr(20), Bindings: binding("sensor.battery")},
		{ID: "motion", Name: "Motion", Type: "motion", Bindings: binding("binary_sensor.motion")},
		{ID: "action", Name: "Action", Type: "button", Bindings: binding("button.action")},
		{ID: "mode", Name: "Mode", Type: "select", Bindings: binding("select.mode")},
		{ID: "white", Name: "White", Type: "light", Features: []string{"color_temperature"}, Bindings: binding("light.white")},
		{ID: "remote", Name: "Remote", Type: "stateless_switch", Bindings: map[string]Binding{"single": {EntityRef: EntityRef{EntityID: "event.click"}}}},
	}}}}
	return b, d
}
func TestComposedServicesPreserveUnknownAndUseCurrentColor(t *testing.T) {
	b, d := compositionFixture()
	r, set := activated(t, b, d)
	s, err := set.Get("combined")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Services) != 8 || len(b.actions) != 0 {
		t.Fatal("compile executed actions or lost services")
	}
	get := func(id string) Value {
		v, ok := s.Capability(id)
		if !ok {
			t.Fatal(id)
		}
		return v
	}
	if c := get("white.color_temperature"); c.Available || c.Value != nil || !c.CanWrite {
		t.Fatalf("missing CT was invented or control disabled: %+v", c)
	}
	if c := get("action.action"); !c.Available || !c.CanWrite || c.Value != nil {
		t.Fatalf("never-pressed action unavailable: %+v", c)
	}
	if c := get("mode.value"); c.Available || !c.CanWrite {
		t.Fatalf("unknown selection cannot be configured: %+v", c)
	}
	if get("battery.low").Value != true || get("outlet.in_use").Value != true || get("motion.value").Value != false {
		t.Fatal("wrong sensor mapping")
	}
	entity := b.inventory.Entities[0]
	entity.Attributes["hs_color"] = []any{float64(30), float64(80)}
	r.Update(entity)
	_, err = set.Execute(context.Background(), "combined", Command{"lamp.hue", float64(240)})
	if err != nil {
		t.Fatal(err)
	}
	color := b.actions[0].Data["hs_color"].([]float64)
	if color[0] != 240 || color[1] != 80 {
		t.Fatalf("stale saturation reused: %v", color)
	}
	_, err = set.Execute(context.Background(), "combined", Command{"action.action", true})
	if err != nil {
		t.Fatal(err)
	}
	if b.actions[1].Service != "press" {
		t.Fatal("wrong action")
	}
	_, err = set.Execute(context.Background(), "combined", Command{"mode.value", "B"})
	if err != nil {
		t.Fatal(err)
	}
	if b.actions[2].Data["option"] != "B" {
		t.Fatal("wrong enum action")
	}
}
func TestButtonEventsDoNotReplayOrCoalesce(t *testing.T) {
	b, d := compositionFixture()
	r, set := activated(t, b, d)
	events, cancel := set.SubscribeEvents()
	defer cancel()
	select {
	case e := <-events:
		t.Fatalf("replayed inventory event: %+v", e)
	default:
	}
	start := time.Date(2026, 12, 4, 1, 0, 0, 0, time.UTC)
	for i := 0; i < 100; i++ {
		timestamp := start.Add(time.Duration(i) * time.Millisecond).Format(time.RFC3339Nano)
		r.Update(Entity{ID: "event.click", State: timestamp, UpdatedAt: timestamp, Attributes: map[string]any{"event_type": "Click"}})
	}
	for i := 0; i < 100; i++ {
		select {
		case e := <-events:
			if e.DeviceID != "combined" || e.Capability != "remote.single" || e.Value != 0 || e.Timestamp != start.Add(time.Duration(i)*time.Millisecond).Format(time.RFC3339Nano) {
				t.Fatalf("bad ordered event %d: %+v", i, e)
			}
		case <-time.After(time.Second):
			t.Fatal("lost button event", i)
		}
	}
	// Polling/re-reading the last observed event cannot trigger Home automations.
	last := start.Add(99 * time.Millisecond).Format(time.RFC3339Nano)
	r.Update(Entity{ID: "event.click", State: last, UpdatedAt: last, Attributes: map[string]any{"event_type": "Click"}})
	select {
	case e := <-events:
		t.Fatalf("replayed unchanged event: %+v", e)
	default:
	}
}

func TestWaitingButtonObservationIsDistinctFromAnUnavailableSource(t *testing.T) {
	b, d := compositionFixture()
	for i := range b.inventory.Entities {
		if b.inventory.Entities[i].ID == "event.click" {
			b.inventory.Entities[i].State = "unknown"
		}
	}
	r, set := activated(t, b, d)
	read := func() Value {
		snapshot, err := set.Get("combined")
		if err != nil {
			t.Fatal(err)
		}
		value, ok := snapshot.Capability("remote.single")
		if !ok {
			t.Fatal("declared button capability was removed")
		}
		return value
	}
	if value := read(); value.Available || value.Value != nil || value.ErrorCode != "awaiting_event" || value.Error == "" || value.Label != "Remote · 單按" {
		t.Fatalf("waiting button was fabricated or reported as an unrelated failure: %+v", value)
	}
	r.Update(Entity{ID: "event.click", State: "2026-12-04T01:00:00Z", Attributes: map[string]any{"event_type": "Click"}})
	if value := read(); !value.Available || value.ErrorCode != "" || value.Error != "" {
		t.Fatalf("fresh event retained the waiting status: %+v", value)
	}
	r.Suspend()
	if value := read(); value.Available || value.ErrorCode == "awaiting_event" || value.Error != "HA runtime is not ready" {
		t.Fatalf("offline source was presented as an idle button: %+v", value)
	}
}

func TestServiceValidationRejectsMistypedOrAmbiguousSources(t *testing.T) {
	for _, mutate := range []func(*Definition){func(d *Definition) {
		d.Devices[0].Services[1].Bindings["in_use"] = Binding{EntityRef: EntityRef{EntityID: "sensor.battery"}}
	}, func(d *Definition) {
		d.Devices[0].Services[0].Features = append(d.Devices[0].Services[0].Features, "fake")
	}, func(d *Definition) { d.Devices[0].Services[2].LowBatteryThreshold = nil }} {
		b, d := compositionFixture()
		mutate(&d)
		_, err := New(b).Prepare(context.Background(), d)
		if err == nil {
			t.Fatal("invalid service accepted", fmt.Sprint(d))
		}
	}
}
