package devices

import (
	"context"
	"encoding/json"
	"fmt"
)

const Version = 1
const SchemaVersion = 1

type Definition struct {
	SchemaVersion int                `json:"schema_version"`
	Devices       []DeviceDefinition `json:"devices"`
}

type DeviceDefinition struct {
	ID       string              `json:"id"`
	Name     string              `json:"name"`
	Profile  string              `json:"profile"`
	Features []string            `json:"features,omitempty"`
	HomeKit  Publication         `json:"homekit"`
	Bindings map[string]Binding  `json:"bindings"`
	Services []ServiceDefinition `json:"services,omitempty"`
	Unmapped []UnmappedEntity    `json:"unmapped,omitempty"`
	Inputs   []TelevisionInput   `json:"inputs,omitempty"`
	Source   *SourceReference    `json:"source,omitempty"`
}

// A missing source is the original HA definition format. Python sources pin an
// installed, immutable adapter revision; configuration is a private store key.
type SourceReference struct {
	Type      string `json:"type"`
	Adapter   string `json:"adapter"`
	Revision  string `json:"revision"`
	DeviceKey string `json:"device_key"`
	ConfigRef string `json:"config_ref"`
}

func (d DeviceDefinition) SourceType() string {
	if d.Source == nil {
		return "ha"
	}
	return d.Source.Type
}

// Identifier and ID are persistent, Agent-maintained identities. Reordering or
// renaming an input does not change its HomeKit identifier or semantic IID key.
type TelevisionInput struct {
	ID         string `json:"id"`
	Identifier int    `json:"identifier"`
	Name       string `json:"name"`
	Source     string `json:"source"`
	Type       string `json:"type"`
}

// Additional services remain part of the same physical accessory. Their IDs
// are semantic, persistent IID keys, independent of service order.
type ServiceDefinition struct {
	ID                  string             `json:"id"`
	Name                string             `json:"name"`
	Type                string             `json:"type"`
	Features            []string           `json:"features,omitempty"`
	Bindings            map[string]Binding `json:"bindings"`
	LowBatteryThreshold *float64           `json:"low_battery_threshold,omitempty"`
}

type UnmappedEntity struct {
	EntityRef
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type ServiceDescriptor struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Type         string            `json:"type"`
	Capabilities map[string]string `json:"capabilities"`
}

type Publication struct {
	Mode           string `json:"mode"`
	LegacyEntityID string `json:"legacy_entity_id,omitempty"`
	Port           int    `json:"port,omitempty"`
}

// RegistryID is authoritative when present. EntityID is a readable locator,
// not the identity of a HomeKit Device. No name or fuzzy matching is performed.
type EntityRef struct {
	EntityID   string `json:"entity_id,omitempty"`
	RegistryID string `json:"registry_id,omitempty"`
	UniqueID   string `json:"unique_id,omitempty"`
	Platform   string `json:"platform,omitempty"`
}

type Binding struct {
	EntityRef
	Capability string     `json:"capability,omitempty"`
	Read       *EntityRef `json:"read,omitempty"`
	Attribute  string     `json:"attribute,omitempty"`
	Unit       string     `json:"unit,omitempty"`
}

type Entity struct {
	ID              string         `json:"entity_id"`
	State           string         `json:"state"`
	Attributes      map[string]any `json:"attributes"`
	UpdatedAt       string         `json:"last_updated"`
	SourceError     string         `json:"source_error,omitempty"`
	SourceErrorCode string         `json:"source_error_code,omitempty"`
}

type RegistryEntity struct {
	ID                string         `json:"id"`
	EntityID          string         `json:"entity_id"`
	UniqueID          string         `json:"unique_id"`
	Platform          string         `json:"platform"`
	DeviceID          string         `json:"device_id"`
	Name              string         `json:"name"`
	SupportedFeatures int            `json:"supported_features"`
	Capabilities      map[string]any `json:"capabilities"`
	Unit              string         `json:"unit_of_measurement"`
}

type Registry struct {
	Entities []RegistryEntity `json:"entities"`
	Devices  []map[string]any `json:"devices"`
}

type Inventory struct {
	Entities []Entity            `json:"entities"`
	Registry Registry            `json:"registry"`
	Services map[string][]string `json:"services"`
}

type Action struct {
	Domain  string         `json:"domain"`
	Service string         `json:"service"`
	Data    map[string]any `json:"data,omitempty"`
	Target  map[string]any `json:"target"`
}

type Backend interface {
	Inventory(context.Context) (Inventory, error)
	Invoke(context.Context, Action) error
	Ready() bool
}

type Capability struct {
	ID          string            `json:"id"`
	Label       string            `json:"label"`
	Kind        string            `json:"kind"`
	Writable    bool              `json:"writable"`
	Unit        string            `json:"unit,omitempty"`
	Min         *float64          `json:"min,omitempty"`
	Max         *float64          `json:"max,omitempty"`
	Step        *float64          `json:"step,omitempty"`
	Options     []string          `json:"options,omitempty"`
	ValueLabels map[string]string `json:"value_labels,omitempty"`
}

type Value struct {
	Capability
	Available bool   `json:"available"`
	CanWrite  bool   `json:"can_write"`
	Value     any    `json:"value,omitempty"`
	Inferred  bool   `json:"inferred,omitempty"`
	Error     string `json:"error,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

type Snapshot struct {
	ProtocolVersion int                 `json:"protocol_version"`
	Revision        string              `json:"revision"`
	ID              string              `json:"id"`
	Name            string              `json:"name"`
	Profile         string              `json:"profile"`
	HomeKit         Publication         `json:"homekit"`
	Capabilities    []Value             `json:"capabilities"`
	Services        []ServiceDescriptor `json:"services,omitempty"`
	Inputs          []TelevisionInput   `json:"inputs,omitempty"`
	Manufacturer    string              `json:"manufacturer,omitempty"`
	Model           string              `json:"model,omitempty"`
}

type DeviceEvent struct {
	DeviceID   string `json:"device_id"`
	Capability string `json:"capability"`
	Value      int    `json:"value"`
	Timestamp  string `json:"timestamp"`
	SourceKey  string `json:"-"`
}

func (s Snapshot) Capability(id string) (Value, bool) {
	for _, c := range s.Capabilities {
		if c.ID == id {
			return c, true
		}
	}
	return Value{}, false
}

type Command struct {
	Capability string `json:"capability"`
	Value      any    `json:"value"`
}

type Receipt struct {
	ProtocolVersion int    `json:"protocol_version"`
	DeviceID        string `json:"device_id"`
	Capability      string `json:"capability"`
	Status          string `json:"status"`
}

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

func failure(code, format string, args ...any) error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Protocol is shared by the Web controller and HAP publisher. Snapshot values
// always come from source observations; a command receipt only means accepted.
type Protocol interface {
	List() ([]Snapshot, error)
	Get(string) (Snapshot, error)
	Execute(context.Context, string, Command) (Receipt, error)
	Subscribe() (<-chan struct{}, func())
}

type Caller interface {
	Call(context.Context, string, any) (json.RawMessage, error)
}
