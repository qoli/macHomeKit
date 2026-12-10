package homekit

import (
	"fmt"
	"slices"

	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/characteristic"
	"github.com/brutella/hap/service"
	"macHomeKit/internal/devices"
)

func climateHasDehumidifier(snapshot devices.Snapshot) bool {
	mode, _ := snapshot.Capability("mode")
	return snapshot.Profile == "climate.v1" && slices.Contains(mode.Options, "dry")
}

func buildClimate(protocol devices.Protocol, snapshot devices.Snapshot, info accessory.Info, bind bindCharacteristic) (*accessory.A, []namedService, error) {
	t := accessory.NewThermostat(info)
	a := t.A
	t.Thermostat.Primary = true
	services := []namedService{{"information", a.Info.S}, {"primary", t.Thermostat.S}}
	identity := func(v any) (any, error) { return v, nil }
	bind(t.Thermostat.CurrentTemperature.C, "temperature", identity, nil)
	bind(t.Thermostat.TargetTemperature.C, "target_temperature", identity, identity)
	mode, _ := snapshot.Capability("mode")
	dehumidifier := climateHasDehumidifier(snapshot)
	seen := map[int]bool{}
	for _, option := range mode.Options {
		if v, ok := devices.HVACMode[option]; ok && !seen[v] {
			t.Thermostat.TargetHeatingCoolingState.ValidVals = append(t.Thermostat.TargetHeatingCoolingState.ValidVals, v)
			seen[v] = true
		}
	}
	bind(t.Thermostat.TargetHeatingCoolingState.C, "mode", func(v any) (any, error) {
		// The thermostat function is inactive while the separate dehumidifier
		// function is selected. The Device Protocol still reports actual dry.
		if dehumidifier && v == "dry" {
			return 0, nil
		}
		n, ok := devices.HVACMode[fmt.Sprint(v)]
		if !ok {
			return nil, fmt.Errorf("unsupported HVAC mode")
		}
		return n, nil
	}, func(v any) (any, error) {
		for _, option := range mode.Options {
			if n, ok := devices.HVACMode[option]; ok && n == v {
				return option, nil
			}
		}
		return nil, fmt.Errorf("unsupported HVAC mode")
	})
	bind(t.Thermostat.CurrentHeatingCoolingState.C, "activity", func(v any) (any, error) {
		if dehumidifier && v == "drying" {
			return 0, nil
		}
		n, ok := devices.HVACAction[fmt.Sprint(v)]
		if !ok {
			return nil, fmt.Errorf("unsupported HVAC activity")
		}
		return n, nil
	}, nil)
	if !dehumidifier {
		return a, services, nil
	}
	if _, ok := snapshot.Capability("humidity"); !ok {
		return nil, nil, fmt.Errorf("dehumidifier requires observed humidity")
	}
	d := service.NewHumidifierDehumidifier()
	d.CurrentHumidifierDehumidifierState.ValidVals = []int{0, 1, 3}
	// This device only dehumidifies. Its fixed supported target is metadata,
	// rather than a writable humidification/automatic mode it cannot perform.
	d.TargetHumidifierDehumidifierState.ValidVals = []int{2}
	d.TargetHumidifierDehumidifierState.MinVal = 2
	d.TargetHumidifierDehumidifierState.MaxVal = 2
	d.TargetHumidifierDehumidifierState.SetValue(2)
	name := characteristic.NewName()
	name.SetValue(snapshot.Name + "除濕")
	d.AddC(name.C)
	bind(d.CurrentRelativeHumidity.C, "humidity", identity, nil)
	bind(d.Active.C, "mode", func(v any) (any, error) {
		if v == "dry" {
			return 1, nil
		}
		return 0, nil
	}, func(v any) (any, error) {
		switch v {
		case 1:
			return "dry", nil
		case 0:
			current, err := protocol.Get(snapshot.ID)
			if err != nil {
				return nil, err
			}
			observed, ok := current.Capability("mode")
			if !ok || !observed.Available {
				return nil, fmt.Errorf("current HVAC mode is unavailable")
			}
			if observed.Value != "dry" {
				return nil, nil // Already off; leave active heating/cooling alone.
			}
			return "off", nil
		}
		return nil, fmt.Errorf("expected dehumidifier Active 0 or 1")
	})
	bind(d.CurrentHumidifierDehumidifierState.C, "activity", func(v any) (any, error) {
		switch v {
		case "drying":
			return characteristic.CurrentHumidifierDehumidifierStateDehumidifying, nil
		case "idle":
			current, err := protocol.Get(snapshot.ID)
			if err != nil {
				return nil, err
			}
			observed, ok := current.Capability("mode")
			if !ok || !observed.Available {
				return nil, fmt.Errorf("current HVAC mode is unavailable")
			}
			if observed.Value == "dry" {
				return characteristic.CurrentHumidifierDehumidifierStateIdle, nil
			}
			return characteristic.CurrentHumidifierDehumidifierStateInactive, nil
		case "off", "heating", "cooling":
			return characteristic.CurrentHumidifierDehumidifierStateInactive, nil
		}
		return nil, fmt.Errorf("unsupported dehumidifier activity")
	}, nil)
	if _, ok := snapshot.Capability("target_humidity"); ok {
		threshold := characteristic.NewRelativeHumidityDehumidifierThreshold()
		d.AddC(threshold.C)
		bind(threshold.C, "target_humidity", identity, identity)
	}
	a.AddS(d.S)
	services = append(services, namedService{"dehumidifier", d.S})
	return a, services, nil
}
