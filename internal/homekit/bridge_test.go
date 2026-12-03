package homekit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/brutella/hap"
	"github.com/brutella/hap/characteristic"
	"github.com/brutella/hap/service"
	"macHomeKit/internal/devices"
)

type fakeProtocol struct {
	snapshot devices.Snapshot
	commands []devices.Command
}

func (p *fakeProtocol) List() ([]devices.Snapshot, error)    { return []devices.Snapshot{p.snapshot}, nil }
func (p *fakeProtocol) Get(string) (devices.Snapshot, error) { return p.snapshot, nil }
func (p *fakeProtocol) Execute(_ context.Context, _ string, c devices.Command) (devices.Receipt, error) {
	p.commands = append(p.commands, c)
	return devices.Receipt{Status: "accepted"}, nil
}
func (p *fakeProtocol) Subscribe() (<-chan struct{}, func()) { return make(chan struct{}), func() {} }
func numberPtr(n float64) *float64                           { return &n }
func fanProtocol() *fakeProtocol {
	return &fakeProtocol{snapshot: devices.Snapshot{ID: "fan", Name: "Combined fan", Profile: "fan.v1", Capabilities: []devices.Value{
		{Capability: devices.Capability{ID: "power", Kind: "boolean", Writable: true}, Available: true, CanWrite: true, Value: true},
		{Capability: devices.Capability{ID: "speed", Kind: "number", Writable: true, Min: numberPtr(0), Max: numberPtr(100), Step: numberPtr(25)}, Available: true, CanWrite: true, Value: float64(50)},
		{Capability: devices.Capability{ID: "oscillation", Kind: "boolean", Writable: true}, Available: true, CanWrite: true, Value: true},
		{Capability: devices.Capability{ID: "temperature", Kind: "number", Unit: "°C"}, Available: true, Value: float64(24)},
		{Capability: devices.Capability{ID: "humidity", Kind: "number", Unit: "%"}, Available: true, Value: float64(60)},
	}}}
}
func TestFanAccessoryCombinesServicesAndUsesDeviceProtocol(t *testing.T) {
	p := fanProtocol()
	a, ss, bindings, err := buildAccessory(p, p.snapshot, "stable-serial")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{service.TypeAccessoryInformation, service.TypeFanV2, service.TypeTemperatureSensor, service.TypeHumiditySensor}
	if len(a.Ss) != len(want) {
		t.Fatalf("wrong number of services: %d", len(a.Ss))
	}
	for i, s := range a.Ss {
		if s.Type != want[i] {
			t.Fatalf("service %d = %s", i, s.Type)
		}
	}
	if len(p.commands) != 0 {
		t.Fatal("building an accessory controlled the device")
	}
	assignIIDs(ss, map[string]uint64{})
	for _, b := range bindings {
		if value, status := b.characteristic.ValueRequest(httptest.NewRequest("GET", "/", nil)); status != 0 || value == nil {
			t.Fatalf("missing observed %s", b.capability)
		}
	}
	temp := bindings[3].characteristic
	p.snapshot.Capabilities[3].Available = false
	p.snapshot.Capabilities[3].Value = nil
	updateCharacteristics(p, bindings)
	if value, status := temp.ValueRequest(httptest.NewRequest("GET", "/", nil)); value != nil || status != -70402 {
		t.Fatalf("offline sensor returned %v/%d", value, status)
	}
	if temp.Value() != float64(24) {
		t.Fatal("offline source overwrote last cached temperature")
	}
	if _, status := bindings[0].characteristic.ValueRequest(nil); status != 0 {
		t.Fatal("offline temperature disabled fan")
	}
}
func TestHAPWritesDoNotPublishRequestedValuesAsObservations(t *testing.T) {
	p := fanProtocol()
	a, ss, bs, err := buildAccessory(p, p.snapshot, "serial")
	if err != nil {
		t.Fatal(err)
	}
	a.Id = 4
	assignIIDs(ss, map[string]uint64{})
	chars := map[[2]uint64]*characteristic.C{}
	observed := map[*characteristic.C]bool{}
	var speed *characteristic.C
	for _, b := range bs {
		chars[[2]uint64{a.Id, b.characteristic.Id}] = b.characteristic
		observed[b.characteristic] = true
		if b.capability == "speed" {
			speed = b.characteristic
		}
	}
	notifications := 0
	speed.OnCValueUpdate(func(*characteristic.C, any, any, *http.Request) { notifications++ })
	handler := observedWriteHandler(func(*http.Request) bool { return true }, chars, observed)
	send := func(v any) *httptest.ResponseRecorder {
		data, _ := json.Marshal(map[string]any{"characteristics": []any{map[string]any{"aid": a.Id, "iid": speed.Id, "value": v}}})
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest("PUT", "/characteristics", strings.NewReader(string(data))))
		return w
	}
	if w := send(75); w.Code != 204 {
		t.Fatalf("write: %d %s", w.Code, w.Body.String())
	}
	if len(p.commands) != 1 || p.commands[0].Capability != "speed" || p.commands[0].Value != float64(75) {
		t.Fatalf("commands %+v", p.commands)
	}
	if notifications != 0 || speed.Value() != float64(50) {
		t.Fatal("HAP optimistically changed observed state")
	}
	if v, status := speed.ValueRequest(nil); status != 0 || v != float64(50) {
		t.Fatal("HAP read returned requested value")
	}
	p.snapshot.Capabilities[1].Value = float64(75)
	updateCharacteristics(p, bs)
	if notifications != 1 || speed.Value() != float64(75) {
		t.Fatal("observed update did not notify HomeKit")
	}
	// Even a request equal to the cache must reach the runtime and be checked.
	if w := send(75); w.Code != 204 || len(p.commands) != 2 {
		t.Fatal("same-value command was silently skipped")
	}
	unauthorized := httptest.NewRecorder()
	observedWriteHandler(func(*http.Request) bool { return false }, chars, observed)(unauthorized, httptest.NewRequest("PUT", "/characteristics", strings.NewReader(`{}`)))
	if unauthorized.Code < 400 || len(p.commands) != 2 {
		t.Fatal("unauthorized command reached runtime")
	}
}

type inventoryBackend struct{ inventory devices.Inventory }

func (b inventoryBackend) Ready() bool { return true }
func (b inventoryBackend) Inventory(context.Context) (devices.Inventory, error) {
	return b.inventory, nil
}
func (b inventoryBackend) Invoke(context.Context, devices.Action) error { return nil }
func preparedDevices(t *testing.T, d devices.Definition) *devices.Set {
	t.Helper()
	backend := inventoryBackend{devices.Inventory{Services: map[string][]string{"fan": {"turn_on", "turn_off"}}}}
	for _, def := range d.Devices {
		backend.inventory.Entities = append(backend.inventory.Entities, devices.Entity{ID: def.Bindings["fan"].EntityID, State: "off", Attributes: map[string]any{}})
	}
	set, err := devices.New(backend).Prepare(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	return set
}
func fanDefinition(id, entity string) devices.DeviceDefinition {
	return devices.DeviceDefinition{ID: id, Name: id, Profile: "fan.v1", HomeKit: devices.Publication{Mode: "bridge", LegacyEntityID: entity}, Bindings: map[string]devices.Binding{"fan": {EntityRef: devices.EntityRef{EntityID: entity}}}}
}
func TestIdentityMigrationIsStableAndValidationDoesNotMutateStore(t *testing.T) {
	dir := t.TempDir()
	original := Config{PIN: "92746183", IDs: map[string]uint64{"fan.first": 4, "fan.second": 5}}
	raw, _ := json.Marshal(original)
	if err := os.WriteFile(filepath.Join(dir, "bridge.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	b, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = b.store.Set("identity.keypair", []byte("keep-private-key")); err != nil {
		t.Fatal(err)
	}
	d := devices.Definition{SchemaVersion: 1, Devices: []devices.DeviceDefinition{fanDefinition("first", "fan.first"), fanDefinition("second", "fan.second")}}
	set := preparedDevices(t, d)
	if err = b.Validate(set); err != nil {
		t.Fatal(err)
	}
	if len(b.config.IDs) != 2 || len(b.config.IIDs) != 0 {
		t.Fatal("dry validation allocated identities")
	}
	p, err := b.prepare(set)
	if err != nil {
		t.Fatal(err)
	}
	if p.accessories[0].Id != 4 || p.accessories[1].Id != 5 || p.config.Serials["first"] != "fan.first" {
		t.Fatal("legacy accessory identity lost")
	}
	b.config = p.config
	if err = b.save(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	d.Devices[0], d.Devices[1] = d.Devices[1], d.Devices[0]
	after, err := reloaded.prepare(preparedDevices(t, d))
	if err != nil {
		t.Fatal(err)
	}
	if after.accessories[0].Id != 5 || after.accessories[1].Id != 4 || !reflect.DeepEqual(after.config.IIDs, p.config.IIDs) {
		t.Fatal("JSON reorder changed AIDs/IIDs")
	}
	if after.config.PIN != original.PIN {
		t.Fatal("pairing PIN changed")
	}
	key, err := reloaded.store.Get("identity.keypair")
	if err != nil || string(key) != "keep-private-key" {
		t.Fatal("private pairing key changed")
	}
	// The old paired Fan service cannot silently become FanV2.
	if err = b.store.Set("controller.pairing", []byte(`{"name":"controller"}`)); err != nil {
		t.Fatal(err)
	}
	fresh, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	delete(fresh.config.IDs, "first")
	if err = fresh.Validate(set); err == nil || !strings.Contains(err.Error(), "explicit paired-accessory migration") {
		t.Fatalf("paired migration not blocked: %v", err)
	}
	if _, err = fresh.store.Get("controller.pairing"); err != nil {
		t.Fatal("pairing was removed")
	}
}
func TestServerInitializationReadsWithoutLifecycleLockReentry(t *testing.T) {
	dir := t.TempDir()
	b, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	def := fanDefinition("fan", "fan.motor")
	def.HomeKit.LegacyEntityID = ""
	set := preparedDevices(t, devices.Definition{SchemaVersion: 1, Devices: []devices.DeviceDefinition{def}})
	done := make(chan error, 1)
	go func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		p, err := b.prepare(set)
		if err == nil {
			_, err = hap.NewServer(b.store, p.root, p.accessories...)
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("HAP constructor deadlocked while reading characteristics")
	}
}
func TestIIDsSurviveOptionalServiceChanges(t *testing.T) {
	p := fanProtocol()
	_, ss, _, err := buildAccessory(p, p.snapshot, "serial")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]uint64{}
	assignIIDs(ss, ids)
	before := map[string]uint64{}
	for k, v := range ids {
		before[k] = v
	}
	// Removing and later re-adding a sensor never reuses its reserved IDs.
	assignIIDs([]namedService{ss[0], ss[1], ss[3]}, ids)
	assignIIDs([]namedService{ss[0], ss[1], ss[2], ss[3]}, ids)
	if !reflect.DeepEqual(before, ids) {
		t.Fatal("optional service changed existing identities")
	}
}
func TestThermostatAdvertisesOnlySupportedModes(t *testing.T) {
	p := &fakeProtocol{snapshot: devices.Snapshot{ID: "ac", Name: "AC", Profile: "climate.v1", Capabilities: []devices.Value{{Capability: devices.Capability{ID: "mode", Options: []string{"off", "cool"}}, Available: true, Value: "cool"}}}}
	a, _, _, err := buildAccessory(p, p.snapshot, "serial")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range a.Ss {
		for _, c := range s.Cs {
			if c.Type == characteristic.TypeTargetHeatingCoolingState {
				if !reflect.DeepEqual(c.ValidVals, []int{0, 2}) {
					t.Fatalf("unsupported modes: %v", c.ValidVals)
				}
				return
			}
		}
	}
	t.Fatal("mode missing")
}
