package devices

import "fmt"

var televisionFeatures = map[string]bool{"volume": true, "volume_set": true, "mute": true, "volume_step": true, "source": true, "remote": true, "wake": true, "hdmi_arc": true, "power_off_when_unreachable": true, "hdmi_arc_off_with_tv": true}

// Values from the pinned HA MediaPlayerEntityFeature. Commands recheck the
// current feature flags, because changing a TV's audio output changes support.
const (
	tvVolume     = 4
	tvMute       = 8
	tvWake       = 128
	tvOff        = 256
	tvVolumeStep = 1024
	tvSource     = 2048
)

var TVRemoteKeys = map[string]string{
	"up": "UP", "down": "DOWN", "left": "LEFT", "right": "RIGHT",
	"select": "ENTER", "back": "BACK", "exit": "EXIT", "home": "HOME",
	"info": "INFO", "play": "PLAY", "pause": "PAUSE", "rewind": "REWIND", "fast_forward": "FASTFORWARD",
}

func validateTelevision(def DeviceDefinition) error {
	if def.Profile != "television.v1" {
		if len(def.Inputs) != 0 {
			return fmt.Errorf("inputs apply only to television.v1")
		}
		return nil
	}
	ids, numbers, sources := map[string]bool{}, map[int]bool{}, map[string]bool{}
	for _, input := range def.Inputs {
		if input.ID == "" || input.Name == "" || input.Source == "" || input.Identifier < 1 || uint64(input.Identifier) > 4294967295 || ids[input.ID] || numbers[input.Identifier] || sources[input.Source] {
			return fmt.Errorf("TV inputs require unique IDs, uint32 identifiers and HA source names")
		}
		if input.Type != "hdmi" && input.Type != "app" && input.Type != "tv" {
			return fmt.Errorf("unsupported TV input type %q", input.Type)
		}
		ids[input.ID], numbers[input.Identifier], sources[input.Source] = true, true, true
	}
	source := false
	volume, volumeSet := false, false
	for _, f := range def.Features {
		if f == "source" {
			source = true
		}
		volume = volume || f == "volume"
		volumeSet = volumeSet || f == "volume_set"
	}
	if volumeSet && !volume {
		return fmt.Errorf("volume_set requires the volume feature")
	}
	if (contains(def.Features, "power_off_when_unreachable") || contains(def.Features, "hdmi_arc_off_with_tv")) && def.SourceType() != "ha" {
		return fmt.Errorf("TV off inference requires an HA webostv source")
	}
	if contains(def.Features, "hdmi_arc_off_with_tv") && !contains(def.Features, "hdmi_arc") {
		return fmt.Errorf("hdmi_arc_off_with_tv requires the hdmi_arc feature")
	}
	if source != (len(def.Inputs) > 0) {
		return fmt.Errorf("source feature and explicit TV inputs must be configured together")
	}
	return nil
}

func tvFeature(e Entity, flag int) bool {
	n, err := numeric(e.Attributes["supported_features"])
	return err == nil && int(n)&flag != 0
}

func tvOn(e Entity) bool {
	switch e.State {
	case "on", "idle", "playing", "paused", "buffering":
		return true
	}
	return false
}

func compileTelevision(def DeviceDefinition, inv Inventory) (haDevice, error) {
	d := haDevice{definition: def}
	id, record, err := resolveIdentity(def.Bindings["media_player"].EntityRef, inv)
	if err != nil {
		return d, err
	}
	if domain(id) != "media_player" {
		return d, fmt.Errorf("TV binding requires media_player")
	}
	if (contains(def.Features, "power_off_when_unreachable") || contains(def.Features, "hdmi_arc_off_with_tv")) && record.Platform != "webostv" {
		return d, fmt.Errorf("TV off inference requires an identified webostv entity")
	}
	// A powered-off webOS entry may be waiting for its first connection and
	// have a registry identity without a state. Compile the declared contract;
	// Runtime keeps every observation/control unavailable until a real state
	// arrives. No synthetic entity is inserted and other Devices still publish.
	if record.ID == "" {
		observed := false
		for _, e := range inv.Entities {
			observed = observed || e.ID == id
		}
		if !observed {
			return d, fmt.Errorf("TV source has neither a registered identity nor a state")
		}
	}
	volumeWritable := false
	for _, feature := range def.Features {
		volumeWritable = volumeWritable || feature == "volume_set"
	}
	add := func(spec Capability, read func(Entity) (any, error), actionDomain, actionService string, write func(Entity, any) (Action, error), allowed func(Entity) bool) error {
		if write != nil && !hasService(inv, actionDomain, actionService) {
			return fmt.Errorf("HA action %s.%s is not registered", actionDomain, actionService)
		}
		d.capabilities = append(d.capabilities, haCapability{spec: spec, readID: id, writeID: id, read: read, write: write, canWrite: allowed})
		return nil
	}
	observedPower := func(e Entity) (any, error) {
		if e.State == "off" {
			return false, nil
		}
		if tvOn(e) {
			return true, nil
		}
		return nil, fmt.Errorf("TV power is %s", e.State)
	}
	_ = add(Capability{ID: "power", Label: "電視電源", Kind: "boolean", ValueLabels: map[string]string{"true": "開啟", "false": "關閉"}}, observedPower, "", "", nil, nil)
	inferPowerOff := func(e Entity) (any, bool) {
		// Explicitly approved policy: only a diagnosed connection failure can
		// infer off. Missing/unknown state, auth and transport errors cannot.
		if contains(def.Features, "power_off_when_unreachable") && (e.State == "off" || e.State == "unavailable") && e.SourceError != "" && e.SourceErrorCode == "webos_unreachable" {
			return false, true
		}
		return nil, false
	}
	if contains(def.Features, "power_off_when_unreachable") {
		d.capabilities[0].inferUnavailable = inferPowerOff
	}
	action := func(domain, service, field string, transform func(any) any) func(Entity, any) (Action, error) {
		return func(e Entity, v any) (Action, error) {
			data := map[string]any{}
			if field != "" {
				if transform != nil {
					v = transform(v)
				}
				data[field] = v
			}
			return Action{Domain: domain, Service: service, Target: map[string]any{"entity_id": id}, Data: data}, nil
		}
	}
	noValue := func(Entity) (any, error) { return nil, nil }
	if err = add(Capability{ID: "power_off", Label: "關閉電視", Kind: "action", Writable: true}, noValue, "media_player", "turn_off", action("media_player", "turn_off", "", nil), func(e Entity) bool { return tvOn(e) && tvFeature(e, tvOff) }); err != nil {
		return d, err
	}
	for _, feature := range def.Features {
		if feature == "volume_set" || feature == "power_off_when_unreachable" || feature == "hdmi_arc_off_with_tv" {
			continue
		}
		var spec Capability
		var read func(Entity) (any, error)
		var write func(Entity, any) (Action, error)
		flag, service, domain := 0, "", "media_player"
		switch feature {
		case "volume":
			spec = Capability{ID: "volume", Label: "音量", Kind: "number", Writable: volumeWritable, Unit: "%", Min: ptr(0), Max: ptr(100), Step: ptr(1)}
			read = func(e Entity) (any, error) {
				if !tvOn(e) {
					return nil, fmt.Errorf("TV is off")
				}
				v, err := numeric(e.Attributes["volume_level"])
				if err != nil || v < 0 || v > 1 {
					return nil, fmt.Errorf("TV volume is unavailable")
				}
				return v * 100, nil
			}
			flag, service = tvVolume, "volume_set"
			if volumeWritable {
				write = action(domain, service, "volume_level", func(v any) any { return v.(float64) / 100 })
			}
		case "mute":
			spec = Capability{ID: "mute", Label: "靜音", Kind: "boolean", Writable: true, ValueLabels: map[string]string{"true": "靜音", "false": "取消靜音"}}
			read = func(e Entity) (any, error) {
				if !tvOn(e) {
					return nil, fmt.Errorf("TV is off")
				}
				return attributeBoolean("is_volume_muted")(e)
			}
			flag, service = tvMute, "volume_mute"
			write = action(domain, service, "is_volume_muted", nil)
		case "volume_step":
			spec = Capability{ID: "volume_step", Label: "調整音量", Kind: "enum_action", Writable: true, Options: []string{"up", "down"}, ValueLabels: map[string]string{"up": "增加音量", "down": "降低音量"}}
			read = noValue
			flag, service = tvVolumeStep, "volume_up"
			if !hasService(inv, domain, "volume_down") {
				return d, fmt.Errorf("HA volume_down is not registered")
			}
			write = func(e Entity, v any) (Action, error) { return action(domain, "volume_"+v.(string), "", nil)(e, v) }
		case "source":
			spec = Capability{ID: "source", Label: "輸入來源", Kind: "enum", Writable: true, ValueLabels: map[string]string{}}
			for _, input := range def.Inputs {
				spec.Options = append(spec.Options, input.Source)
				spec.ValueLabels[input.Source] = input.Name
			}
			read = func(e Entity) (any, error) {
				if !tvOn(e) {
					return nil, fmt.Errorf("TV is off")
				}
				v, ok := e.Attributes["source"].(string)
				if !ok || v == "" {
					return nil, fmt.Errorf("TV source is unavailable")
				}
				// Options constrain commands. A TV can be changed with its own
				// remote to a source outside that allowlist; retain the actual
				// observation so HDMI selection remains available in HomeKit.
				return v, nil
			}
			flag, service = tvSource, "select_source"
			write = func(e Entity, v any) (Action, error) {
				found := false
				for _, option := range stringList(e.Attributes["source_list"]) {
					if option == v {
						found = true
					}
				}
				if !found {
					return Action{}, fmt.Errorf("source is no longer offered by the TV")
				}
				return action(domain, service, "source", nil)(e, v)
			}
		case "hdmi_arc":
			if record.Platform != "webostv" {
				return d, fmt.Errorf("hdmi_arc requires an identified webostv entity")
			}
			spec = Capability{ID: "hdmi_arc", Label: "HDMI ARC", Kind: "boolean", Writable: true, ValueLabels: map[string]string{"true": "HDMI ARC", "false": "未使用 HDMI ARC"}}
			read = func(e Entity) (any, error) {
				if !tvOn(e) {
					return nil, fmt.Errorf("TV is off")
				}
				output, ok := e.Attributes["sound_output"].(string)
				if !ok || output == "" || output == "unknown" || output == "unavailable" {
					return nil, fmt.Errorf("TV sound output is unavailable")
				}
				return output == "external_arc", nil
			}
			domain, service = "webostv", "select_sound_output"
			write = action(domain, service, "sound_output", func(v any) any {
				if v.(bool) {
					return "external_arc"
				}
				return "tv_speaker"
			})
		case "remote":
			if record.Platform != "webostv" {
				return d, fmt.Errorf("remote requires an identified webostv entity")
			}
			spec = Capability{ID: "remote_key", Label: "遙控器", Kind: "enum_action", Writable: true, Options: []string{"up", "down", "left", "right", "select", "back", "exit", "home", "info", "play", "pause", "play_pause", "rewind", "fast_forward"}}
			spec.ValueLabels = map[string]string{"up": "上", "down": "下", "left": "左", "right": "右", "select": "確認", "back": "返回", "exit": "離開", "home": "主頁", "info": "資訊", "play": "播放", "pause": "暫停", "play_pause": "播放／暫停", "rewind": "倒轉", "fast_forward": "快轉"}
			read = noValue
			domain, service = "webostv", "button"
			if !hasService(inv, "media_player", "media_play_pause") {
				return d, fmt.Errorf("HA media_play_pause is not registered")
			}
			write = func(e Entity, v any) (Action, error) {
				if v == "play_pause" {
					return action("media_player", "media_play_pause", "", nil)(e, v)
				}
				return action(domain, service, "button", func(v any) any { return TVRemoteKeys[v.(string)] })(e, v)
			}
		case "wake":
			spec = Capability{ID: "power_on", Label: "開啟電視", Kind: "action", Writable: true}
			read = noValue
			flag, service = tvWake, "turn_on"
			write = action(domain, service, "", nil)
		}
		allowed := func(e Entity) bool {
			if feature == "wake" {
				return tvFeature(e, tvWake)
			}
			return tvOn(e) && (flag == 0 || tvFeature(e, flag))
		}
		if err = add(spec, read, domain, service, write, allowed); err != nil {
			return d, err
		}
		if feature == "hdmi_arc" && contains(def.Features, "hdmi_arc_off_with_tv") {
			d.capabilities[len(d.capabilities)-1].inferUnavailable = func(e Entity) (any, bool) {
				if e.State == "off" && e.SourceError == "" {
					return false, true
				}
				return inferPowerOff(e)
			}
		}
	}
	return compileServices(d, inv)
}
