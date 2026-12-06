package devices

import (
	"context"
	"strings"
	"testing"
)

func televisionFixture() (*testBackend, Definition) {
	b := &testBackend{ready: true, inventory: Inventory{Entities: []Entity{{ID: "media_player.lg", State: "on", Attributes: map[string]any{"supported_features": float64(tvVolume | tvMute | tvOff | tvVolumeStep | tvSource), "volume_level": float64(.39), "is_volume_muted": false, "source": "PC", "source_list": []any{"PC", "YouTube"}}}}, Registry: Registry{Entities: []RegistryEntity{{ID: "lg-reg", EntityID: "media_player.lg", UniqueID: "lg-uuid", Platform: "webostv"}}}, Services: map[string][]string{"media_player": {"turn_off", "turn_on", "volume_set", "volume_mute", "volume_up", "volume_down", "select_source", "media_play_pause"}, "webostv": {"button"}}}}
	d := Definition{SchemaVersion: 1, Devices: []DeviceDefinition{{ID: "lg", Name: "LG", Profile: "television.v1", Features: []string{"volume", "volume_set", "mute", "volume_step", "source", "remote"}, HomeKit: Publication{Mode: "accessory", Port: 51827}, Bindings: map[string]Binding{"media_player": {EntityRef: EntityRef{RegistryID: "lg-reg", UniqueID: "lg-uuid", Platform: "webostv"}}}, Inputs: []TelevisionInput{{ID: "hdmi3", Identifier: 3, Name: "PC", Source: "PC", Type: "hdmi"}, {ID: "youtube", Identifier: 5, Name: "YouTube", Source: "YouTube", Type: "app"}}}}}
	return b, d
}

func TestTelevisionUsesObservedStateAndCurrentProviderFeatures(t *testing.T) {
	b, d := televisionFixture()
	d.Devices[0].Inputs[0].Name = "Desk PC"
	r, set := activated(t, b, d)
	read := func(id string) Value {
		s, _ := set.Get("lg")
		c, ok := s.Capability(id)
		if !ok {
			t.Fatal(id)
		}
		return c
	}
	if len(b.actions) != 0 || read("volume").Value != float64(39) || read("power").Value != true || read("power").Writable {
		t.Fatal("invented state or construction side effect")
	}
	if read("source").ValueLabels["PC"] != "Desk PC" || read("power").ValueLabels["false"] != "關閉" {
		t.Fatal("presentation labels did not follow the declared input and typed capability")
	}
	commands := []Command{{"volume", float64(40)}, {"mute", true}, {"source", "YouTube"}, {"remote_key", "back"}, {"volume_step", "down"}, {"remote_key", "play_pause"}}
	for _, c := range commands {
		if _, err := set.Execute(context.Background(), "lg", c); err != nil {
			t.Fatal(err)
		}
	}
	if b.actions[0].Data["volume_level"] != float64(.4) || b.actions[1].Data["is_volume_muted"] != true || b.actions[2].Data["source"] != "YouTube" || b.actions[3].Domain != "webostv" || b.actions[3].Data["button"] != "BACK" || b.actions[4].Service != "volume_down" || b.actions[5].Service != "media_play_pause" {
		t.Fatalf("incorrect HA routing: %+v", b.actions)
	}
	if read("volume").Value != float64(39) || read("source").Value != "PC" {
		t.Fatal("acknowledgement became observation")
	}
	e := b.inventory.Entities[0]
	e.Attributes["supported_features"] = float64(tvMute | tvOff | tvSource)
	r.Update(e)
	if read("volume").CanWrite {
		t.Fatal("stale audio output feature used")
	}
	_, err := set.Execute(context.Background(), "lg", Command{"volume", float64(50)})
	code(t, err, "source_unavailable")
	e.Attributes["source_list"] = []any{"PC"}
	r.Update(e)
	_, err = set.Execute(context.Background(), "lg", Command{"source", "YouTube"})
	code(t, err, "invalid_value")
	_, err = set.Execute(context.Background(), "lg", Command{"power_on", true})
	code(t, err, "unknown_capability")
	e.State = "off"
	r.Update(e)
	if read("volume").Available || read("mute").Available || read("source").Available || read("remote_key").CanWrite {
		t.Fatal("standby reported stale controls")
	}
	e.State = "unavailable"
	r.Update(e)
	if read("power").Available || read("power").Value != nil {
		t.Fatal("offline fabricated off")
	}
}

func TestTelevisionColdStartUnavailableDoesNotBreakOtherDevices(t *testing.T) {
	b, d := televisionFixture()
	b.inventory.Entities[0].State = "unavailable"
	b.inventory.Entities[0].Attributes = map[string]any{}
	_, set := activated(t, b, d)
	s, _ := set.Get("lg")
	for _, c := range s.Capabilities {
		if c.CanWrite || c.Available {
			t.Fatalf("offline TV usable: %+v", c)
		}
	}
	d.Devices[0].HomeKit.Mode = "bridge"
	d.Devices[0].HomeKit.Port = 0
	if d.Validate() == nil {
		t.Fatal("TV allowed behind a bridge")
	}
	d.Devices[0].HomeKit = Publication{Mode: "accessory", Port: 51826}
	if d.Validate() == nil {
		t.Fatal("colliding HAP port accepted")
	}
}

func TestRegisteredTelevisionWithoutStateRemainsUnavailable(t *testing.T) {
	b, d := televisionFixture()
	b.inventory.Entities = nil
	r, set := activated(t, b, d)
	s, _ := set.Get("lg")
	for _, c := range s.Capabilities {
		if c.Available || c.CanWrite || c.Value != nil {
			t.Fatalf("missing HA state fabricated data: %+v", c)
		}
	}
	_, err := set.Execute(context.Background(), "lg", Command{"source", "PC"})
	code(t, err, "source_unavailable")
	r.Update(Entity{ID: "media_player.lg", State: "on", Attributes: map[string]any{"source": "PC", "source_list": []any{"PC", "YouTube"}, "supported_features": float64(tvSource | tvOff)}})
	s, _ = set.Get("lg")
	v, _ := s.Capability("source")
	if !v.Available || v.Value != "PC" || !v.CanWrite {
		t.Fatal("first real observation was not used")
	}
	b.inventory.Registry.Entities = nil
	if _, err = r.Prepare(context.Background(), d); err == nil {
		t.Fatal("missing authoritative identity accepted")
	}
}

func TestTelevisionInputAllowlistDoesNotExposeOtherHAForegroundSources(t *testing.T) {
	b, d := televisionFixture()
	d.Devices[0].Inputs = d.Devices[0].Inputs[:1]
	r, set := activated(t, b, d)
	_, err := set.Execute(context.Background(), "lg", Command{"source", "YouTube"})
	code(t, err, "invalid_value")
	if len(b.actions) != 0 {
		t.Fatal("an unpublished source command reached HA")
	}
	e := b.inventory.Entities[0]
	e.Attributes["source"] = "YouTube"
	r.Update(e)
	s, _ := set.Get("lg")
	v, _ := s.Capability("source")
	if !v.Available || !v.CanWrite || v.Value != "YouTube" || len(v.Options) != 1 || v.Options[0] != "PC" {
		t.Fatal("unpublished foreground app broke HDMI selection or became a command option")
	}
}

func TestTelevisionHDMIARCSwitchUsesObservedOutput(t *testing.T) {
	b, d := televisionFixture()
	d.Devices[0].Features = append(d.Devices[0].Features, "hdmi_arc")
	b.inventory.Services["webostv"] = append(b.inventory.Services["webostv"], "select_sound_output")
	b.inventory.Entities[0].Attributes["sound_output"] = "external_arc"
	r, set := activated(t, b, d)
	read := func() Value {
		s, _ := set.Get("lg")
		v, ok := s.Capability("hdmi_arc")
		if !ok {
			t.Fatal("missing HDMI ARC switch")
		}
		return v
	}
	if v := read(); !v.Available || !v.CanWrite || v.Kind != "boolean" || v.Value != true || len(b.actions) != 0 {
		t.Fatalf("invalid initial observation: %+v", v)
	}
	for _, on := range []bool{false, true} {
		if _, err := set.Execute(context.Background(), "lg", Command{"hdmi_arc", on}); err != nil {
			t.Fatal(err)
		}
		if read().Value != true {
			t.Fatal("command acknowledgement changed the observed output")
		}
	}
	for i, output := range []string{"tv_speaker", "external_arc"} {
		a := b.actions[i]
		if a.Domain != "webostv" || a.Service != "select_sound_output" || a.Target["entity_id"] != "media_player.lg" || a.Data["sound_output"] != output || len(a.Data) != 1 {
			t.Fatalf("incorrect audio output command: %+v", a)
		}
	}
	e := b.inventory.Entities[0]
	for _, output := range []string{"tv_speaker", "external_optical", "headphone", "external_arc"} {
		e.Attributes["sound_output"] = output
		r.Update(e)
		if v := read(); !v.Available || !v.CanWrite || v.Value != (output == "external_arc") {
			t.Fatalf("output %s: %+v", output, v)
		}
	}
	for _, output := range []any{nil, "", "unknown", "unavailable", false} {
		e.Attributes["sound_output"] = output
		r.Update(e)
		if v := read(); v.Available || v.Value != nil || v.Error == "" {
			t.Fatalf("missing output fabricated off: %+v", v)
		}
	}
	e.Attributes["sound_output"] = "external_arc"
	for _, state := range []string{"off", "unavailable", "unknown"} {
		e.State = state
		r.Update(e)
		if v := read(); v.Available || v.CanWrite || v.Value != nil {
			t.Fatalf("offline output retained a value/control: %+v", v)
		}
		_, err := set.Execute(context.Background(), "lg", Command{"hdmi_arc", false})
		code(t, err, "source_unavailable")
	}
	if len(b.actions) != 2 {
		t.Fatal("offline audio command reached HA")
	}
}

func TestTelevisionHDMIARCRequiresWebOSActionAndExplicitFeature(t *testing.T) {
	b, d := televisionFixture()
	b.inventory.Entities[0].Attributes["sound_output"] = "external_arc"
	r, set := activated(t, b, d)
	s, _ := set.Get("lg")
	if _, ok := s.Capability("hdmi_arc"); ok {
		t.Fatal("undeclared audio control was exposed")
	}
	d.Devices[0].Features = append(d.Devices[0].Features, "hdmi_arc")
	if _, err := r.Prepare(context.Background(), d); err == nil || !strings.Contains(err.Error(), "webostv.select_sound_output is not registered") {
		t.Fatal("missing sound output action accepted or obscured", err)
	}
	b.inventory.Services["webostv"] = append(b.inventory.Services["webostv"], "select_sound_output")
	b.inventory.Registry.Entities[0].Platform = "other_tv"
	d.Devices[0].Bindings["media_player"] = Binding{EntityRef: EntityRef{RegistryID: "lg-reg"}}
	d.Devices[0].Features = []string{"source", "hdmi_arc"}
	if _, err := r.Prepare(context.Background(), d); err == nil || !strings.Contains(err.Error(), "hdmi_arc requires an identified webostv entity") {
		t.Fatal("webOS sound output action bound to another provider or obscured", err)
	}
}
