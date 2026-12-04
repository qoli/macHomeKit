package homekit

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/brutella/hap/characteristic"
	"macHomeKit/internal/devices"
)

func TestComposedHAPServicesHaveTypedWritesAndNullUnknowns(t *testing.T) {
	p := &fakeProtocol{snapshot: devices.Snapshot{ID: "combined", Name: "Combined", Profile: "accessory.v1", Capabilities: []devices.Value{
		{Capability: devices.Capability{ID: "lamp.power", Kind: "boolean", Writable: true}, Available: true, CanWrite: true, Value: true},
		{Capability: devices.Capability{ID: "lamp.brightness", Kind: "number", Writable: true, Min: numberPtr(0), Max: numberPtr(100)}, Available: true, CanWrite: true, Value: float64(50)},
		{Capability: devices.Capability{ID: "lamp.ct", Kind: "number", Writable: true, Min: numberPtr(1700), Max: numberPtr(6500)}, Available: false, CanWrite: true},
		{Capability: devices.Capability{ID: "action.fire", Kind: "action", Writable: true}, Available: true, CanWrite: true},
		{Capability: devices.Capability{ID: "mode.value", Kind: "enum", Writable: true, Options: []string{"A", "B"}}, Available: true, CanWrite: true, Value: "A"},
	}, Services: []devices.ServiceDescriptor{
		{ID: "lamp", Name: "Lamp", Type: "light", Capabilities: map[string]string{"power": "lamp.power", "brightness": "lamp.brightness", "color_temperature": "lamp.ct"}},
		{ID: "action", Name: "Action", Type: "button", Capabilities: map[string]string{"action": "action.fire"}},
		{ID: "mode", Name: "Mode", Type: "select", Capabilities: map[string]string{"value": "mode.value"}},
		{ID: "remote", Name: "Remote", Type: "stateless_switch", Capabilities: map[string]string{"single": "remote.click"}},
	}}}
	a, ss, bs, err := buildAccessory(p, p.snapshot, "serial")
	if err != nil {
		t.Fatal(err)
	}
	a.Id = 8
	assignIIDs(ss, map[string]uint64{})
	if len(p.commands) != 0 {
		t.Fatal("accessory construction invoked an action")
	}
	if !ss[1].value.Primary {
		t.Fatal("composed accessory has no primary service")
	}
	var ct, brightness, action *characteristic.C
	var optionB *characteristic.C
	chars := map[[2]uint64]*characteristic.C{}
	observed := map[*characteristic.C]bool{}
	for _, b := range bs {
		chars[[2]uint64{a.Id, b.characteristic.Id}] = b.characteristic
		if !b.event {
			observed[b.characteristic] = true
		}
		switch b.capability {
		case "lamp.ct":
			ct = b.characteristic
		case "lamp.brightness":
			brightness = b.characteristic
		case "action.fire":
			action = b.characteristic
		case "mode.value":
			v, _ := b.characteristic.ValueRequest(nil)
			if v == false {
				optionB = b.characteristic
			}
		}
	}
	raw, err := json.Marshal(ct)
	if err != nil || !strings.Contains(string(raw), `"value":null`) {
		t.Fatalf("unknown CT became a numeric default: %s %v", raw, err)
	}
	raw, err = json.Marshal(brightness)
	if err != nil || !strings.Contains(string(raw), `"format":"int"`) || !strings.Contains(string(raw), `"value":50`) {
		t.Fatalf("brightness is not a HAP signed integer: %s %v", raw, err)
	}
	handler := observedWriteHandler(func(*http.Request) bool { return true }, chars, observed)
	send := func(c *characteristic.C, v any) {
		body, _ := json.Marshal(map[string]any{"characteristics": []any{map[string]any{"aid": a.Id, "iid": c.Id, "value": v}}})
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest("PUT", "/characteristics", strings.NewReader(string(body))))
		if w.Code != 204 {
			t.Fatalf("write %s: %d %s", c.Type, w.Code, w.Body.String())
		}
	}
	send(brightness, 80)
	if p.commands[0].Value != float64(80) {
		t.Fatal("HAP integer brightness not normalized to protocol number")
	}
	if brightness.Value() != 50 {
		t.Fatal("accepted integer write changed observed brightness")
	}
	p.snapshot.Capabilities[1].Value = float64(65)
	updateCharacteristics(p, bs)
	if brightness.Value() != 65 {
		t.Fatal("fresh integer observation did not update cache")
	}
	if _, valid := hapInput(brightness, 80.5); valid {
		t.Fatal("fractional integer write accepted")
	}
	send(ct, 200)
	if p.commands[1].Value != float64(5000) {
		t.Fatal("mired was not converted to Kelvin")
	}
	send(optionB, false)
	if len(p.commands) != 2 {
		t.Fatal("turning option off sent an unset/alternative selection")
	}
	send(optionB, true)
	if p.commands[2].Value != "B" {
		t.Fatal("select option mismatch")
	}
	send(action, false)
	if len(p.commands) != 3 {
		t.Fatal("action off executed HA press")
	}
	send(action, true)
	if len(p.commands) != 4 || p.commands[3].Value != true {
		t.Fatal("action did not execute exactly once")
	}
	if v, status := action.ValueRequest(nil); status != 0 || v != false {
		t.Fatal("one-shot action remained latched on")
	}
	eventNotifications := 0
	for _, b := range bs {
		if b.event {
			b.characteristic.OnCValueUpdate(func(*characteristic.C, any, any, *http.Request) { eventNotifications++ })
			b.characteristic.SetValueRequest(0, nil)
			b.characteristic.SetValueRequest(0, nil)
		}
	}
	if eventNotifications != 2 {
		t.Fatal("repeated single clicks were coalesced")
	}
}
