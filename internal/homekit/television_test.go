package homekit

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/brutella/hap"
	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/characteristic"
	"github.com/brutella/hap/service"
	"macHomeKit/internal/devices"
)

func TestTelevisionPublicationHasIndependentIdentity(t *testing.T) {
	dir := t.TempDir()
	p, err := NewPublisher(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.bridge.store.Set("controller.pairing", []byte("preserve-bridge-pairing")); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, "bridge.json"))
	if err != nil {
		t.Fatal(err)
	}
	d := devices.Definition{SchemaVersion: 1, Devices: []devices.DeviceDefinition{{ID: "lg", Name: "LG", Profile: "television.v1", HomeKit: devices.Publication{Mode: "accessory", Port: 51827}, Bindings: map[string]devices.Binding{"media_player": {EntityRef: devices.EntityRef{EntityID: "media_player.lg"}}}}}}
	r := devices.New(inventoryBackend{devices.Inventory{Entities: []devices.Entity{{ID: "media_player.lg", State: "off"}}, Services: map[string][]string{"media_player": {"turn_off"}}}})
	set, err := r.Prepare(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	r.Activate(set)
	if err = p.Validate(set); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(p.accessoryDir("lg")); !os.IsNotExist(err) {
		t.Fatal("validation wrote a new accessory directory")
	}
	if err = os.MkdirAll(p.accessoryDir("lg"), 0700); err != nil {
		t.Fatal(err)
	}
	b, err := New(p.accessoryDir("lg"))
	if err != nil {
		t.Fatal(err)
	}
	b.standalone = "lg"
	plan, err := b.prepare(set)
	if err != nil {
		t.Fatal(err)
	}
	if plan.root.Id != 1 || plan.root.Type != accessory.TypeTelevision || len(plan.accessories) != 0 || plan.config.IDs["lg"] != 1 {
		t.Fatal("TV is not a standalone root")
	}
	if _, err = hap.NewServer(b.store, plan.root); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join(dir, "bridge.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("TV setup changed bridge identity")
	}
	if raw, err := p.bridge.store.Get("controller.pairing"); err != nil || string(raw) != "preserve-bridge-pairing" {
		t.Fatal("bridge pairing was changed")
	}
}

func TestTelevisionInputIdentityAndActionWrites(t *testing.T) {
	p := &fakeProtocol{snapshot: devices.Snapshot{ID: "lg", Name: "LG C3", Profile: "television.v1", Inputs: []devices.TelevisionInput{{ID: "hdmi3", Identifier: 3, Name: "PC", Source: "PC", Type: "hdmi"}, {ID: "youtube", Identifier: 5, Name: "YouTube", Source: "YouTube", Type: "app"}}, Capabilities: []devices.Value{
		{Capability: devices.Capability{ID: "power", Kind: "boolean"}, Available: true, Value: true},
		{Capability: devices.Capability{ID: "power_off", Kind: "action", Writable: true}, Available: true, CanWrite: true},
		{Capability: devices.Capability{ID: "source", Kind: "enum", Writable: true}, Available: true, CanWrite: true, Value: "PC"},
		{Capability: devices.Capability{ID: "remote_key", Kind: "enum_action", Writable: true}, Available: true, CanWrite: true},
		{Capability: devices.Capability{ID: "volume", Kind: "number"}, Available: true, Value: float64(39)},
		{Capability: devices.Capability{ID: "mute", Kind: "boolean", Writable: true}, Available: true, CanWrite: true, Value: false},
		{Capability: devices.Capability{ID: "volume_step", Kind: "enum_action", Writable: true}, Available: true, CanWrite: true},
	}}}
	a, ss, bs, err := buildAccessory(p, p.snapshot, "lg-stable")
	if err != nil {
		t.Fatal(err)
	}
	if a.Type != accessory.TypeTelevision || len(a.Ss) != 5 || len(a.Ss[1].Linked) != 3 || len(p.commands) != 0 {
		t.Fatal("incorrect TV topology or constructor side effect")
	}
	ids := map[string]uint64{}
	assignIIDs(ss, ids)
	before := map[string]uint64{}
	for k, v := range ids {
		before[k] = v
	}
	var active, source, remote, volume, step *characteristic.C
	for _, b := range bs {
		switch b.characteristic.Type {
		case characteristic.TypeActive:
			active = b.characteristic
		case characteristic.TypeActiveIdentifier:
			source = b.characteristic
		case characteristic.TypeRemoteKey:
			remote = b.characteristic
		case characteristic.TypeVolume:
			volume = b.characteristic
		case characteristic.TypeVolumeSelector:
			step = b.characteristic
		}
	}
	request := httptest.NewRequest("PUT", "/characteristics", nil)
	if _, status := active.SetValueRequestFunc(1, request); status == 0 {
		t.Fatal("unsupported wake accepted")
	}
	if _, status := source.SetValueRequestFunc(5, request); status != 0 {
		t.Fatal("source rejected")
	}
	if _, status := remote.SetValueRequestFunc(11, request); status != 0 {
		t.Fatal("play/pause rejected")
	}
	if _, status := step.SetValueRequestFunc(1, request); status != 0 {
		t.Fatal("relative volume rejected")
	}
	if p.commands[0].Capability != "source" || p.commands[0].Value != "YouTube" || p.commands[1].Value != "play_pause" || p.commands[2].Value != "down" {
		t.Fatalf("incorrect commands %+v", p.commands)
	}
	if volume.IsWritable() || volume.Value() != 39 || source.Value() != 3 {
		t.Fatal("ARC exposes an absolute control or accepted request became observation")
	}
	p.snapshot.Capabilities[2].Value = "Other TV app"
	if value, status := source.ValueRequest(nil); status != 0 || value != 0 {
		t.Fatal("a real source outside the allowlist made HDMI selection unavailable or guessed an HDMI")
	}
	p.snapshot.Capabilities[2].Available = false
	if _, status := source.ValueRequest(nil); status == 0 {
		t.Fatal("missing source became identifier zero")
	}
	p.snapshot.Capabilities[2].Available = true
	p.snapshot.Capabilities[2].Value = "PC"
	p.snapshot.Inputs[0], p.snapshot.Inputs[1] = p.snapshot.Inputs[1], p.snapshot.Inputs[0]
	p.snapshot.Inputs[0].Name = "New label"
	_, ss, _, err = buildAccessory(p, p.snapshot, "lg-stable")
	if err != nil {
		t.Fatal(err)
	}
	assignIIDs(ss, ids)
	if !reflect.DeepEqual(before, ids) {
		t.Fatal("renaming/reordering changed IIDs")
	}
	if ss[1].value.Type != service.TypeTelevision {
		t.Fatal("primary service changed")
	}
}

func TestTelevisionHDMIARCAddsObservedSwitchWithoutChangingExistingIIDs(t *testing.T) {
	p := &fakeProtocol{snapshot: devices.Snapshot{ID: "lg", Name: "LG C3", Profile: "television.v1", Capabilities: []devices.Value{
		{Capability: devices.Capability{ID: "power", Kind: "boolean"}, Available: true, Value: true},
		{Capability: devices.Capability{ID: "power_off", Kind: "action", Writable: true}, Available: true, CanWrite: true},
	}}}
	_, services, _, err := buildAccessory(p, p.snapshot, "lg-stable")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]uint64{}
	assignIIDs(services, ids)
	before := map[string]uint64{}
	for k, v := range ids {
		before[k] = v
	}
	p.snapshot.Capabilities = append(p.snapshot.Capabilities, devices.Value{Capability: devices.Capability{ID: "hdmi_arc", Label: "HDMI ARC", Kind: "boolean", Writable: true}, Available: true, CanWrite: true, Value: true})
	a, services, bindings, err := buildAccessory(p, p.snapshot, "lg-stable")
	if err != nil {
		t.Fatal(err)
	}
	assignIIDs(services, ids)
	for k, v := range before {
		if ids[k] != v {
			t.Fatalf("existing IID changed: %s", k)
		}
	}
	var on *characteristic.C
	for _, b := range bindings {
		if b.capability == "hdmi_arc" {
			on = b.characteristic
		}
	}
	if on == nil || a.Type != accessory.TypeTelevision || len(a.Ss) != 3 || a.Ss[2].Type != service.TypeSwitch || on.Type != characteristic.TypeOn || !on.IsWritable() || len(p.commands) != 0 {
		t.Fatal("HDMI ARC is not a native switch on the existing TV")
	}
	request := httptest.NewRequest("PUT", "/characteristics", nil)
	for _, want := range []bool{false, true} {
		if _, status := on.SetValueRequestFunc(want, request); status != 0 {
			t.Fatal("audio switch command rejected")
		}
		if got := p.commands[len(p.commands)-1]; got.Capability != "hdmi_arc" || got.Value != want {
			t.Fatalf("incorrect audio command: %+v", got)
		}
		if v, status := on.ValueRequest(nil); status != 0 || v != true || on.Value() != true {
			t.Fatal("accepted command became an audio observation")
		}
	}
	p.snapshot.Capabilities[2].Value = false
	if v, status := on.ValueRequest(nil); status != 0 || v != false {
		t.Fatal("non-ARC observation was not reflected")
	}
	p.snapshot.Capabilities[2].Available = false
	if _, status := on.ValueRequest(nil); status == 0 {
		t.Fatal("unavailable output became off")
	}
}

func TestTelevisionInferredOffUsesPowerWithoutFabricatingSecondaryValues(t *testing.T) {
	p := &fakeProtocol{snapshot: devices.Snapshot{ID: "lg", Name: "LG C3", Profile: "television.v1", Inputs: []devices.TelevisionInput{{ID: "hdmi3", Identifier: 3, Name: "PC", Source: "PC", Type: "hdmi"}}, Capabilities: []devices.Value{
		{Capability: devices.Capability{ID: "power", Kind: "boolean"}, Available: true, Value: false, Inferred: true, Error: "connection timeout"},
		{Capability: devices.Capability{ID: "power_off", Kind: "action", Writable: true}},
		{Capability: devices.Capability{ID: "source", Kind: "enum", Writable: true}},
		{Capability: devices.Capability{ID: "hdmi_arc", Kind: "boolean", Writable: true}},
	}}}
	_, _, bindings, err := buildAccessory(p, p.snapshot, "lg-stable")
	if err != nil {
		t.Fatal(err)
	}
	for _, binding := range bindings {
		v, status := binding.characteristic.ValueRequest(nil)
		if binding.capability == "power" {
			if status != 0 || v != 0 {
				t.Fatalf("marked off was not readable by HomeKit: %v, %d", v, status)
			}
			p.snapshot.Capabilities[0].Available = false
			if _, status = binding.characteristic.ValueRequest(nil); status == 0 {
				t.Fatal("HA failure retained a readable power value")
			}
			p.snapshot.Capabilities[0].Available = true
		} else if status == 0 {
			t.Fatalf("missing secondary reading was fabricated: %s", binding.capability)
		}
	}
	if len(p.commands) != 0 {
		t.Fatal("publication controlled the television")
	}
}

func TestTelevisionAndDependentARCExposeTheirApprovedOffValuesTogether(t *testing.T) {
	p := &fakeProtocol{snapshot: devices.Snapshot{ID: "lg", Name: "LG C3", Profile: "television.v1", Capabilities: []devices.Value{
		{Capability: devices.Capability{ID: "power", Kind: "boolean"}, Available: true, Value: false, Inferred: true, Error: "connection timeout"},
		{Capability: devices.Capability{ID: "power_off", Kind: "action", Writable: true}},
		{Capability: devices.Capability{ID: "hdmi_arc", Kind: "boolean", Writable: true}, Available: true, Value: false, Inferred: true, Error: "connection timeout"},
	}}}
	a, _, bindings, err := buildAccessory(p, p.snapshot, "lg-stable")
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Ss) != 3 || a.Ss[1].Type != service.TypeTelevision || a.Ss[2].Type != service.TypeSwitch {
		t.Fatal("dependent ARC changed existing accessory topology")
	}
	for _, binding := range bindings {
		v, status := binding.characteristic.ValueRequest(nil)
		if status != 0 || binding.capability == "power" && v != 0 || binding.capability == "hdmi_arc" && v != false {
			t.Fatalf("approved off was not readable: %s = %v, status %d", binding.capability, v, status)
		}
	}
	if len(p.commands) != 0 {
		t.Fatal("displaying dependent off values sent a command")
	}
}
