package homekit

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/characteristic"
	"macHomeKit/internal/devices"
)

func TestAirPurifierUsesNativeObservedControls(t *testing.T) {
	p := &fakeProtocol{snapshot: devices.Snapshot{ID: "purifier", Name: "Purifier", Profile: "air_purifier.v1", Capabilities: []devices.Value{
		{Capability: devices.Capability{ID: "power", Kind: "boolean", Writable: true}, Available: true, CanWrite: true, Value: false},
		{Capability: devices.Capability{ID: "speed", Kind: "number", Unit: "%", Writable: true, Min: numberPtr(0), Max: numberPtr(100), Step: numberPtr(100.0 / 9)}, Available: true, CanWrite: true, Value: float64(100.0 / 9)},
		{Capability: devices.Capability{ID: "automatic", Kind: "boolean", Writable: true}, Available: true, CanWrite: true, Value: true},
	}}}
	a, ss, bindings, err := buildAccessory(p, p.snapshot, "stable-serial")
	if err != nil {
		t.Fatal(err)
	}
	if a.Type != accessory.TypeAirPurifier || !ss[1].value.Primary || ss[1].value.Type != "BB" || len(p.commands) != 0 {
		t.Fatal("purifier did not publish as a native, passive AirPurifier")
	}
	chars := map[string]*characteristic.C{}
	for _, s := range a.Ss {
		for _, c := range s.Cs {
			chars[c.Type] = c
		}
	}
	active := chars[characteristic.TypeActive]
	state := chars[characteristic.TypeCurrentAirPurifierState]
	automatic := chars[characteristic.TypeTargetAirPurifierState]
	if value, code := state.ValueRequest(nil); code != 0 || value != 0 {
		t.Fatal("actual off was not inactive", value, code)
	}
	r := httptest.NewRequest("PUT", "/characteristics", nil)
	if _, code := active.SetValueRequestFunc(1, r); code != 0 {
		t.Fatal(code)
	}
	if value, code := active.ValueRequest(nil); code != 0 || value != 0 {
		t.Fatal("power acknowledgement became an observation", value, code)
	}
	if _, code := automatic.SetValueRequestFunc(0, r); code != 0 || p.commands[1].Value != false {
		t.Fatal("native manual mode did not map to automatic=false")
	}
	p.snapshot.Capabilities[0].Value = true
	updateCharacteristics(p, bindings)
	if value, code := state.ValueRequest(nil); code != 0 || value != 2 {
		t.Fatal("observed running state was not purifying", value, code)
	}
	p.snapshot.Capabilities[0].Available = false
	p.snapshot.Capabilities[0].Value = nil
	updateCharacteristics(p, bindings)
	if value, code := active.ValueRequest(nil); code == 0 || value != nil {
		t.Fatal("unavailable became off", value, code)
	}
	// Manual-only hardware retains the required HAP target characteristic as
	// one fixed supported mode, without inventing an automatic device control.
	p.snapshot.Capabilities = p.snapshot.Capabilities[:2]
	_, manual, _, err := buildAccessory(p, p.snapshot, "stable-serial")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range manual[1].value.Cs {
		if c.Type == characteristic.TypeActive {
			raw, err := json.Marshal(c)
			if err != nil || !strings.Contains(string(raw), `"value":null`) {
				t.Fatal("unobserved initial power serialized as a default", string(raw), err)
			}
		}
		if c.Type == characteristic.TypeTargetAirPurifierState && (len(c.ValidVals) != 1 || c.ValidVals[0] != 0 || c.MaxVal != 0) {
			t.Fatal("manual-only purifier advertised automatic mode")
		}
	}
}

func TestPurifierManualSelectionSurvivesPowerOnPreset(t *testing.T) {
	// Home submits mode before Active when selecting Manual from Off. The
	// physical purifier applies its automatic preset on power-on, so Active
	// must be applied before the requested mode in this same HAP transaction.
	active := characteristic.NewActive()
	mode := characteristic.NewTargetAirPurifierState()
	active.Id, mode.Id = 4, 6
	power, automatic := false, false
	active.SetValueRequestFunc = func(value any, _ *http.Request) (any, int) {
		power = value == 1
		if power {
			automatic = true
		}
		return nil, 0
	}
	mode.SetValueRequestFunc = func(value any, _ *http.Request) (any, int) {
		automatic = value == 1
		return nil, 0
	}
	handler := observedWriteHandler(func(*http.Request) bool { return true },
		map[[2]uint64]*characteristic.C{{20, 4}: active.C, {20, 6}: mode.C},
		map[*characteristic.C]bool{active.C: true, mode.C: true})
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodPut, "/characteristics", strings.NewReader(
		`{"characteristics":[{"aid":20,"iid":6,"value":0},{"aid":20,"iid":4,"value":1}]}`)))
	if w.Code != http.StatusNoContent || !power || automatic {
		t.Fatalf("power-on preset overrode requested Manual mode: status=%d power=%t automatic=%t", w.Code, power, automatic)
	}
	if active.Value() != 0 || mode.Value() != 0 {
		t.Fatal("HAP transaction fabricated an observation")
	}
}
