package homekit

import (
	"fmt"
	"math"
	"net/url"

	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/characteristic"
	"github.com/brutella/hap/service"
	"macHomeKit/internal/devices"
)

type bindCharacteristic func(*characteristic.C, string, func(any) (any, error), func(any) (any, error))

func buildServices(a *accessory.A, snapshot devices.Snapshot, bind bindCharacteristic) ([]namedService, []bound, error) {
	var result []namedService
	var events []bound
	identity := func(v any) (any, error) { return v, nil }
	toInt := func(v any) (any, error) {
		n, ok := v.(float64)
		if !ok {
			return nil, fmt.Errorf("expected number")
		}
		return int(math.Round(n)), nil
	}
	fromInt := func(v any) (any, error) {
		switch n := v.(type) {
		case int:
			return float64(n), nil
		case float64:
			return n, nil
		}
		return nil, fmt.Errorf("expected number")
	}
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
	for _, def := range snapshot.Services {
		key := "service/" + def.ID
		add := func(s *service.S, suffix, name string) {
			c := characteristic.NewName()
			c.SetValue(name)
			s.AddC(c.C)
			a.AddS(s)
			result = append(result, namedService{key + suffix, s})
		}
		cap := func(role string) string { return def.Capabilities[role] }
		switch def.Type {
		case "switch":
			s := service.NewSwitch()
			bind(s.On.C, cap("power"), identity, identity)
			add(s.S, "", def.Name)
		case "outlet":
			s := service.NewOutlet()
			bind(s.On.C, cap("power"), identity, identity)
			bind(s.OutletInUse.C, cap("in_use"), identity, nil)
			add(s.S, "", def.Name)
		case "light":
			s := service.NewLightbulb()
			bind(s.On.C, cap("power"), identity, identity)
			if cap("brightness") != "" {
				c := characteristic.NewBrightness()
				s.AddC(c.C)
				bind(c.C, cap("brightness"), toInt, fromInt)
			}
			if cap("hue") != "" {
				h := characteristic.NewHue()
				sat := characteristic.NewSaturation()
				s.AddC(h.C)
				s.AddC(sat.C)
				bind(h.C, cap("hue"), identity, identity)
				bind(sat.C, cap("saturation"), identity, identity)
			}
			if cap("color_temperature") != "" {
				meta, _ := snapshot.Capability(cap("color_temperature"))
				c := characteristic.NewColorTemperature()
				c.MinVal = int(math.Ceil(1e6 / *meta.Max))
				c.MaxVal = int(math.Floor(1e6 / *meta.Min))
				s.AddC(c.C)
				bind(c.C, cap("color_temperature"), func(v any) (any, error) {
					n, ok := v.(float64)
					if !ok || n <= 0 {
						return nil, fmt.Errorf("missing Kelvin value")
					}
					return int(math.Round(1e6 / n)), nil
				}, func(v any) (any, error) {
					n, err := fromInt(v)
					if err != nil || n.(float64) <= 0 {
						return nil, fmt.Errorf("invalid mired value")
					}
					return math.Round(1e6 / n.(float64)), nil
				})
			}
			add(s.S, "", def.Name)
		case "temperature":
			s := service.NewTemperatureSensor()
			bind(s.CurrentTemperature.C, cap("value"), identity, nil)
			add(s.S, "", def.Name)
		case "humidity":
			s := service.NewHumiditySensor()
			bind(s.CurrentRelativeHumidity.C, cap("value"), identity, nil)
			add(s.S, "", def.Name)
		case "battery":
			s := service.NewBatteryService()
			s.ChargingState.SetValue(2)
			bind(s.BatteryLevel.C, cap("value"), toInt, nil)
			bind(s.StatusLowBattery.C, cap("low"), boolInt, nil)
			add(s.S, "", def.Name)
		case "motion":
			s := service.NewMotionSensor()
			bind(s.MotionDetected.C, cap("value"), identity, nil)
			add(s.S, "", def.Name)
		case "button":
			s := service.NewSwitch()
			bind(s.On.C, cap("action"), func(any) (any, error) { return false, nil }, identity)
			add(s.S, "", def.Name)
		case "select", "select_action":
			meta, _ := snapshot.Capability(cap("value"))
			for _, option := range meta.Options {
				s := service.NewSwitch()
				bind(s.On.C, cap("value"), func(v any) (any, error) {
					if def.Type == "select_action" {
						return false, nil
					}
					str, ok := v.(string)
					if !ok {
						return nil, fmt.Errorf("missing selected option")
					}
					return str == option, nil
				}, func(v any) (any, error) {
					enabled, ok := v.(bool)
					if !ok {
						return nil, fmt.Errorf("expected boolean")
					}
					if !enabled {
						return nil, nil
					}
					return option, nil
				})
				add(s.S, "/option/"+url.PathEscape(option), def.Name+" · "+option)
			}
		case "stateless_switch":
			s := service.NewStatelessProgrammableSwitch()
			configuredName := characteristic.NewConfiguredName()
			configuredName.SetValue(def.Name)
			s.AddC(configuredName.C)
			index := characteristic.NewServiceLabelIndex()
			index.SetValue(1)
			s.AddC(index.C)
			label := service.NewServiceLabel()
			label.ServiceLabelNamespace.SetValue(1)
			s.AddS(label.S)
			var valid []int
			for index, role := range []string{"single", "double", "long"} {
				if cap(role) == "" {
					continue
				}
				valid = append(valid, index)
				events = append(events, bound{deviceID: snapshot.ID, capability: cap(role), characteristic: s.ProgrammableSwitchEvent.C, event: true})
			}
			s.ProgrammableSwitchEvent.ValidVals = valid
			add(s.S, "", def.Name)
			add(label.S, "/label", def.Name+" 按鍵標籤")
		default:
			return nil, nil, fmt.Errorf("unsupported HomeKit service %s", def.Type)
		}
	}
	return result, events, nil
}
