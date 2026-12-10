package homekit

import (
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/brutella/hap/characteristic"
	"github.com/brutella/hap/service"
	"macHomeKit/internal/devices"
)

func climateProtocol() *fakeProtocol {
	return &fakeProtocol{snapshot: devices.Snapshot{ID: "ac", Name: "Living AC", Profile: "climate.v1", Capabilities: []devices.Value{
		{Capability: devices.Capability{ID: "mode", Kind: "enum", Writable: true, Options: []string{"cool", "dry", "heat", "off"}}, Available: true, CanWrite: true, Value: "dry"},
		{Capability: devices.Capability{ID: "activity", Kind: "enum"}, Available: true, Value: "drying"},
		{Capability: devices.Capability{ID: "temperature", Kind: "number", Unit: "°C"}, Available: true, Value: float64(24.4)},
		{Capability: devices.Capability{ID: "target_temperature", Kind: "number", Unit: "°C", Writable: true, Min: numberPtr(16), Max: numberPtr(31)}, Available: true, CanWrite: true, Value: float64(26)},
		{Capability: devices.Capability{ID: "humidity", Kind: "number", Unit: "%"}, Available: true, Value: float64(87)},
		{Capability: devices.Capability{ID: "target_humidity", Kind: "number", Unit: "%", Writable: true, Min: numberPtr(30), Max: numberPtr(80), Step: numberPtr(5)}, Available: true, CanWrite: true, Value: float64(55)},
	}}}
}

func TestClimatePublishesNativeDehumidifierAndPreservesThermostatIdentity(t *testing.T) {
	p := climateProtocol()
	a, ss, bindings, err := buildAccessory(p, p.snapshot, "serial")
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Ss) != 3 || ss[1].key != "primary" || ss[1].value.Type != service.TypeThermostat || ss[2].key != "dehumidifier" || ss[2].value.Type != service.TypeHumidifierDehumidifier || len(p.commands) != 0 {
		t.Fatal("not one passive accessory with two native controls")
	}
	chars := func(index int) map[string]*characteristic.C {
		out := map[string]*characteristic.C{}
		for _, c := range ss[index].value.Cs {
			out[c.Type] = c
		}
		return out
	}
	thermostat, dry := chars(1), chars(2)
	read := func(c *characteristic.C, want any) {
		t.Helper()
		if value, status := c.ValueRequest(nil); status != 0 || value != want {
			t.Fatalf("characteristic %s: got %v status %d, want %v", c.Type, value, status, want)
		}
	}
	read(dry[characteristic.TypeActive], 1)
	read(dry[characteristic.TypeCurrentHumidifierDehumidifierState], 3)
	read(dry[characteristic.TypeCurrentRelativeHumidity], float64(87))
	read(dry[characteristic.TypeRelativeHumidityDehumidifierThreshold], float64(55))
	read(thermostat[characteristic.TypeTargetHeatingCoolingState], 0)
	read(thermostat[characteristic.TypeCurrentHeatingCoolingState], 0)
	if !reflect.DeepEqual(thermostat[characteristic.TypeTargetHeatingCoolingState].ValidVals, []int{2, 1, 0}) || !reflect.DeepEqual(dry[characteristic.TypeTargetHumidifierDehumidifierState].ValidVals, []int{2}) {
		t.Fatal("invented thermostat or humidification modes")
	}
	threshold := dry[characteristic.TypeRelativeHumidityDehumidifierThreshold]
	if threshold.MinVal != float64(30) || threshold.MaxVal != float64(80) || threshold.StepVal != float64(5) {
		t.Fatal("humidity metadata differs from typed source")
	}
	r := httptest.NewRequest("PUT", "/characteristics", nil)
	if _, status := threshold.SetValueRequestFunc(float64(60), r); status != 0 || p.commands[0] != (devices.Command{Capability: "target_humidity", Value: float64(60)}) {
		t.Fatal("target humidity did not use shared protocol")
	}
	read(threshold, float64(55))
	active := dry[characteristic.TypeActive]
	if _, status := active.SetValueRequestFunc(0, r); status != 0 || p.commands[1] != (devices.Command{Capability: "mode", Value: "off"}) {
		t.Fatal("dehumidifier off did not stop dry mode")
	}
	read(active, 1) // Acceptance alone must not become an off observation.
	p.snapshot.Capabilities[0].Value = "cool"
	p.snapshot.Capabilities[1].Value = "cooling"
	updateCharacteristics(p, bindings)
	read(active, 0)
	read(dry[characteristic.TypeCurrentHumidifierDehumidifierState], 0)
	read(thermostat[characteristic.TypeTargetHeatingCoolingState], 2)
	if _, status := active.SetValueRequestFunc(0, r); status != 0 || len(p.commands) != 2 {
		t.Fatal("turning off an inactive dehumidifier stopped cooling")
	}
	if _, status := active.SetValueRequestFunc(1, r); status != 0 || p.commands[2] != (devices.Command{Capability: "mode", Value: "dry"}) {
		t.Fatal("native dehumidifier did not select dry")
	}
	read(active, 0)
	p.snapshot.Capabilities[0].Available = false
	p.snapshot.Capabilities[0].Value = nil
	if _, status := active.SetValueRequestFunc(0, r); status == 0 || len(p.commands) != 3 {
		t.Fatal("unknown mode caused a guessed shutdown")
	}
	if value, status := active.ValueRequest(nil); status == 0 || value != nil {
		t.Fatal("missing mode became inactive")
	}
	read(dry[characteristic.TypeCurrentRelativeHumidity], float64(87))
	p.snapshot.Capabilities[0].Available = true
	p.snapshot.Capabilities[0].Value = "dry"
	p.snapshot.Capabilities[1].Value = "idle"
	updateCharacteristics(p, bindings)
	read(dry[characteristic.TypeCurrentHumidifierDehumidifierState], 1)
	// Adding the extra function must not renumber original thermostat IIDs.
	ids := map[string]uint64{}
	assignIIDs(ss[:2], ids)
	before := map[string]uint64{}
	for k, v := range ids {
		before[k] = v
	}
	assignIIDs(ss, ids)
	for k, v := range before {
		if ids[k] != v {
			t.Fatal("thermostat identity changed", k)
		}
	}
}
