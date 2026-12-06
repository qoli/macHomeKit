package homekit

import (
	"fmt"
	"log"
	"net/http"

	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/characteristic"
	"github.com/brutella/hap/service"
	"macHomeKit/internal/devices"
)

type characteristicBinder func(*characteristic.C, string, func(any) (any, error), func(any) (any, error))

// Television services are just another consumer of the Device protocol.
// Provider service names and webOS key codes are confined to devices/television.
func buildTelevision(protocol devices.Protocol, snapshot devices.Snapshot, info accessory.Info, bind characteristicBinder) (*accessory.A, []namedService, error) {
	a := accessory.New(info, accessory.TypeTelevision)
	tv := service.NewTelevision()
	tv.Primary = true
	tv.ConfiguredName.SetValue(snapshot.Name)
	tv.SleepDiscoveryMode.SetValue(1)
	a.AddS(tv.S)
	ss := []namedService{{"information", a.Info.S}, {"primary", tv.S}}
	identity := func(v any) (any, error) { return v, nil }
	boolInt := func(v any) (any, error) {
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("expected boolean")
		}
		if b {
			return 1, nil
		}
		return 0, nil
	}
	bind(tv.Active.C, "power", boolInt, nil)
	// The observed boolean remains readable even when only shutdown is
	// configured. An unsupported wake request fails; it never claims success.
	tv.Active.SetValueRequestFunc = func(v any, r *http.Request) (any, int) {
		capability := "power_off"
		if v == 1 {
			capability = "power_on"
		}
		if _, ok := snapshot.Capability(capability); !ok {
			return nil, -70412
		}
		_, err := protocol.Execute(r.Context(), snapshot.ID, devices.Command{Capability: capability, Value: true})
		if err != nil {
			log.Printf("HomeKit TV %s/%s failed: %v", snapshot.ID, capability, err)
			return nil, -70402
		}
		log.Printf("HomeKit command accepted device=%s capability=%s client=%s", snapshot.ID, capability, r.RemoteAddr)
		return nil, 0
	}
	if _, ok := snapshot.Capability("source"); ok {
		to := func(v any) (any, error) {
			for _, input := range snapshot.Inputs {
				if input.Source == v {
					return input.Identifier, nil
				}
			}
			// HAP identifier zero means no configured input is selected. The
			// provider supplied a real source; never label it as a guessed HDMI.
			return 0, nil
		}
		from := func(v any) (any, error) {
			for _, input := range snapshot.Inputs {
				if input.Identifier == v {
					return input.Source, nil
				}
			}
			return nil, fmt.Errorf("unknown input identifier")
		}
		bind(tv.ActiveIdentifier.C, "source", to, from)
		for _, input := range snapshot.Inputs {
			s := service.NewInputSource()
			s.ConfiguredName.SetValue(input.Name)
			s.IsConfigured.SetValue(1)
			s.CurrentVisibilityState.SetValue(0)
			typeID := map[string]int{"hdmi": 3, "app": 10, "tv": 2}[input.Type]
			s.InputSourceType.SetValue(typeID)
			number := characteristic.NewIdentifier()
			number.SetValue(input.Identifier)
			s.AddC(number.C)
			a.AddS(s.S)
			tv.Linked = append(tv.Linked, s.S)
			ss = append(ss, namedService{"input/" + input.ID, s.S})
		}
	} else {
		// ActiveIdentifier is required by HAP, but a device with no sources has
		// no meaningful selection. Keep it read-only, identifier zero.
		tv.ActiveIdentifier.Permissions = []string{characteristic.PermissionRead}
	}
	if _, ok := snapshot.Capability("remote_key"); ok {
		remote := characteristic.NewRemoteKey()
		tv.AddC(remote.C)
		keys := map[int]string{0: "rewind", 1: "fast_forward", 4: "up", 5: "down", 6: "left", 7: "right", 8: "select", 9: "back", 10: "exit", 11: "play_pause", 15: "info"}
		remote.ValidVals = []int{0, 1, 4, 5, 6, 7, 8, 9, 10, 11, 15}
		bind(remote.C, "remote_key", identity, func(v any) (any, error) {
			key, ok := keys[v.(int)]
			if !ok {
				return nil, fmt.Errorf("unsupported remote key")
			}
			return key, nil
		})
	}
	_, mute := snapshot.Capability("mute")
	_, volume := snapshot.Capability("volume")
	_, step := snapshot.Capability("volume_step")
	if mute || volume || step {
		speaker := service.NewSpeaker()
		// Mute is mandatory for a TelevisionSpeaker. Do not invent its state.
		if !mute {
			return nil, nil, fmt.Errorf("TelevisionSpeaker requires observed mute")
		}
		bind(speaker.Mute.C, "mute", identity, identity)
		control := characteristic.NewVolumeControlType()
		volumeCapability, _ := snapshot.Capability("volume")
		if volumeCapability.Writable {
			control.SetValue(3)
		} else if volume && step {
			control.SetValue(2)
		} else if step {
			control.SetValue(1)
		}
		speaker.AddC(control.C)
		if volume {
			v := characteristic.NewVolume()
			speaker.AddC(v.C)
			var from func(any) (any, error)
			if volumeCapability.Writable {
				from = func(x any) (any, error) { return float64(x.(int)), nil }
			} else {
				v.Permissions = []string{characteristic.PermissionRead, characteristic.PermissionEvents}
			}
			bind(v.C, "volume", func(x any) (any, error) { return int(x.(float64) + 0.5), nil }, from)
		}
		if step {
			v := characteristic.NewVolumeSelector()
			speaker.AddC(v.C)
			bind(v.C, "volume_step", identity, func(x any) (any, error) {
				if x == 0 {
					return "up", nil
				}
				return "down", nil
			})
		}
		a.AddS(speaker.S)
		tv.Linked = append(tv.Linked, speaker.S)
		ss = append(ss, namedService{"speaker", speaker.S})
	}
	if _, ok := snapshot.Capability("hdmi_arc"); ok {
		s := service.NewSwitch()
		name := characteristic.NewName()
		name.SetValue("HDMI ARC")
		s.AddC(name.C)
		bind(s.On.C, "hdmi_arc", identity, identity)
		a.AddS(s.S)
		ss = append(ss, namedService{"hdmi_arc", s.S})
	}
	return a, ss, nil
}
