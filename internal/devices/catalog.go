package devices

import _ "embed"

//go:embed schema.json
var Schema []byte

type Profile struct {
	ID                 string   `json:"id"`
	PrimaryBinding     string   `json:"primary_binding"`
	OptionalBindings   []string `json:"optional_bindings"`
	Features           []string `json:"features"`
	Capabilities       []string `json:"capabilities"`
	HomeKitServices    []string `json:"homekit_services"`
	AdditionalServices []string `json:"additional_services,omitempty"`
}

// Versioned profiles define semantics. JSON binds sources; it cannot inject
// executable transforms, HA service names, or arbitrary HAP characteristics.
func Profiles() []Profile {
	return []Profile{
		{ID: "air_purifier.v1", PrimaryBinding: "power", OptionalBindings: []string{}, Features: []string{"speed", "automatic"}, Capabilities: []string{"power", "speed?", "automatic?"}, HomeKitServices: []string{"AirPurifier"}},
		{ID: "television.v1", PrimaryBinding: "media_player", OptionalBindings: []string{}, Features: []string{"volume", "volume_set", "mute", "volume_step", "source", "remote", "wake", "hdmi_arc", "power_off_when_unreachable", "hdmi_arc_off_with_tv"}, Capabilities: []string{"power", "power_off", "volume?", "mute?", "volume_step?", "source?", "remote_key?", "power_on?", "hdmi_arc?"}, HomeKitServices: []string{"Television (accessory mode)", "InputSource?", "TelevisionSpeaker?", "Switch (HDMI ARC)?"}},
		{ID: "fan.v1", PrimaryBinding: "fan", OptionalBindings: []string{"temperature", "humidity", "controls_locked"}, Features: []string{"speed", "oscillation"}, Capabilities: []string{"power", "speed?", "oscillation?", "temperature?", "humidity?", "controls_locked?"}, HomeKitServices: []string{"FanV2", "TemperatureSensor?", "HumiditySensor?"}},
		{ID: "climate.v1", PrimaryBinding: "climate", OptionalBindings: []string{"temperature", "humidity"}, Features: []string{"dehumidifier"}, Capabilities: []string{"power", "mode", "target_temperature", "temperature", "activity", "humidity?", "target_humidity?"}, HomeKitServices: []string{"Thermostat", "HumiditySensor?", "HumidifierDehumidifier?"}},
		{ID: "switch.v1", PrimaryBinding: "switch", OptionalBindings: []string{}, Features: []string{}, Capabilities: []string{"power"}, HomeKitServices: []string{"Switch"}},
		{ID: "accessory.v1", PrimaryBinding: "", OptionalBindings: []string{}, Features: []string{}, Capabilities: []string{}, HomeKitServices: []string{}, AdditionalServices: []string{"switch", "outlet", "light", "temperature", "humidity", "battery", "motion", "button", "select", "select_action", "stateless_switch"}},
	}
}
