package devices

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

func online(e Entity) bool { return e.State != "unavailable" && e.State != "unknown" && e.State != "" }

func numeric(value any) (float64, error) {
	var n float64
	switch v := value.(type) {
	case float64:
		n = v
	case string:
		var err error
		n, err = strconv.ParseFloat(v, 64)
		if err != nil {
			return 0, fmt.Errorf("not a numeric value: %q", v)
		}
	default:
		return 0, fmt.Errorf("missing or non-numeric value")
	}
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, fmt.Errorf("non-finite numeric value")
	}
	return n, nil
}

// ValidateValue checks the declared type and range before a command is queued
// or executed. It does not read or control a source.
func ValidateValue(c Capability, value any) error {
	switch c.Kind {
	case "boolean", "action":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("expected boolean")
		}
	case "number":
		n, ok := value.(float64)
		if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
			return fmt.Errorf("expected finite number")
		}
		if c.Min != nil && n < *c.Min || c.Max != nil && n > *c.Max {
			return fmt.Errorf("value is outside the supported range")
		}
	case "enum", "enum_action":
		v, ok := value.(string)
		if !ok {
			return fmt.Errorf("expected enum string")
		}
		for _, o := range c.Options {
			if o == v {
				return nil
			}
		}
		return fmt.Errorf("unsupported value %q", v)
	}
	return nil
}
func domain(id string) string { d, _, _ := strings.Cut(id, "."); return d }
func ptr(v float64) *float64  { return &v }

func writableSource(e Entity) bool { return e.State != "unavailable" && e.State != "" }
