// Package pluginsdk provides a zero-dependency Go SDK for building
// jetlinks-edge-plugin/v2 multiplexed external process plugins over stdio NDJSON.
package pluginsdk

import "time"

const (
	// ProtocolVersionV2 is the multiplexed external plugin protocol version.
	ProtocolVersionV2 = "jetlinks-edge-plugin/v2"

	// KindDriver identifies a southbound collection plugin.
	KindDriver = "driver"
	// KindNorth identifies a northbound delivery plugin.
	KindNorth = "north"
)

// Quality represents the sampling quality of a tag value.
type Quality string

const (
	QualityGood      Quality = "good"
	QualityBad       Quality = "bad"
	QualityUncertain Quality = "uncertain"
)

// Access represents the read/write access mode of a tag.
type Access string

const (
	AccessRO Access = "ro"
	AccessWO Access = "wo"
	AccessRW Access = "rw"
)

// ConfigFieldType identifies a dynamic form field type rendered by the web console.
type ConfigFieldType string

const (
	ConfigFieldText     ConfigFieldType = "text"
	ConfigFieldPassword ConfigFieldType = "password"
	ConfigFieldNumber   ConfigFieldType = "number"
	ConfigFieldBoolean  ConfigFieldType = "boolean"
	ConfigFieldSelect   ConfigFieldType = "select"
	ConfigFieldTextarea ConfigFieldType = "textarea"
)

// ConfigOption is a selectable option for a select ConfigField.
type ConfigOption struct {
	Label string      `json:"label"`
	Value interface{} `json:"value"`
}

// ConfigField describes a plugin configuration field and its basic constraints.
type ConfigField struct {
	Key          string          `json:"key"`
	Label        string          `json:"label"`
	Type         ConfigFieldType `json:"type"`
	Required     bool            `json:"required,omitempty"`
	DefaultValue interface{}     `json:"defaultValue,omitempty"`
	Placeholder  string          `json:"placeholder,omitempty"`
	Description  string          `json:"description,omitempty"`
	Min          *float64        `json:"min,omitempty"`
	Max          *float64        `json:"max,omitempty"`
	Step         *float64        `json:"step,omitempty"`
	Options      []ConfigOption  `json:"options,omitempty"`
}

// ExtensionDescriptor declares plugin metadata, capabilities, and dynamic schemas.
type ExtensionDescriptor struct {
	Type             string        `json:"type"`
	Name             string        `json:"name"`
	Description      string        `json:"description,omitempty"`
	Version          string        `json:"version"`
	Runtime          string        `json:"runtime,omitempty"`
	ProtocolVersion  string        `json:"protocolVersion,omitempty"`
	Capabilities     []string      `json:"capabilities,omitempty"`
	ConnectionSchema []ConfigField `json:"connectionSchema,omitempty"`
	TagSchema        []ConfigField `json:"tagSchema,omitempty"`
	ConfigSchema     []ConfigField `json:"configSchema,omitempty"`
	BindingSchema    []ConfigField `json:"bindingSchema,omitempty"`
}

// Manifest describes a hot-pluggable external plugin JSON manifest file.
type Manifest struct {
	APIVersion string              `json:"apiVersion"`
	Kind       string              `json:"kind"`
	Command    string              `json:"command"`
	Args       []string            `json:"args,omitempty"`
	Descriptor ExtensionDescriptor `json:"descriptor"`
}

// InstanceInit carries the payload sent to initInstance.
type InstanceInit struct {
	InstanceID string                 `json:"instanceId"`
	Name       string                 `json:"name,omitempty"`
	AppID      string                 `json:"appId,omitempty"`
	Config     map[string]interface{} `json:"config,omitempty"`
}

// Tag mirrors the host core.Tag wire representation.
type Tag struct {
	ID                  string                 `json:"id"`
	GroupID             string                 `json:"groupId"`
	Name                string                 `json:"name"`
	Address             string                 `json:"address"`
	Type                string                 `json:"type"`
	ByteOrder           string                 `json:"byteOrder,omitempty"`
	Bit                 int                    `json:"bit,omitempty"`
	Decimal             float64                `json:"decimal,omitempty"`
	Bias                float64                `json:"bias,omitempty"`
	Precision           int                    `json:"precision,omitempty"`
	Deadband            float64                `json:"deadband,omitempty"`
	ReportOnChange      bool                   `json:"reportOnChange,omitempty"`
	MinReportIntervalMs int                    `json:"minReportIntervalMs,omitempty"`
	ValueMap            map[string]string      `json:"valueMap,omitempty"`
	Access              Access                 `json:"access"`
	Description         string                 `json:"description,omitempty"`
	Config              map[string]interface{} `json:"config,omitempty"`
}

// TagValue mirrors the host core.TagValue wire representation.
type TagValue struct {
	TagID   string      `json:"tagId"`
	Name    string      `json:"name"`
	Value   interface{} `json:"value"`
	Quality Quality     `json:"quality"`
	Time    time.Time   `json:"time"`
	Error   string      `json:"error,omitempty"`
}

// TagWrite represents one item in a writeTags batch request.
type TagWrite struct {
	Tag   Tag         `json:"tag"`
	Value interface{} `json:"value"`
}

// TagWriteResult reports the per-tag result of a writeTags call.
type TagWriteResult struct {
	TagID string `json:"tagId"`
	Error string `json:"error,omitempty"`
}

// DeviceConfig mirrors the host core.DeviceConfig wire representation.
type DeviceConfig struct {
	ProductID string `json:"productId"`
	DeviceID  string `json:"deviceId"`
	SecureID  string `json:"secureId,omitempty"`
	SecureKey string `json:"secureKey,omitempty"`
}

// GroupNorthAppBinding mirrors the host core.GroupNorthAppBinding wire representation.
type GroupNorthAppBinding struct {
	GroupID    string                 `json:"groupId"`
	NorthAppID string                 `json:"northAppId"`
	Config     map[string]interface{} `json:"config,omitempty"`
	CreatedAt  time.Time              `json:"createdAt,omitempty"`
}

// Group mirrors the host core.Group wire representation.
type Group struct {
	ID           string                 `json:"id"`
	Name         string                 `json:"name"`
	Description  string                 `json:"description,omitempty"`
	ConnectionID string                 `json:"connectionId"`
	Driver       string                 `json:"driver,omitempty"`
	Mode         string                 `json:"mode,omitempty"`
	IntervalMs   int                    `json:"intervalMs"`
	Config       map[string]interface{} `json:"config,omitempty"`
	Enabled      bool                   `json:"enabled"`
	NorthAppID   string                 `json:"northAppId,omitempty"`
	Bindings     []GroupNorthAppBinding `json:"bindings,omitempty"`
	Device       DeviceConfig           `json:"device"`
}

// NodeItem mirrors the host core.NodeItem wire representation for node browsing.
type NodeItem struct {
	ID            string                 `json:"id"`
	Name          string                 `json:"name"`
	Folder        bool                   `json:"folder"`
	Type          string                 `json:"type,omitempty"`
	AccessModes   []string               `json:"accessModes,omitempty"`
	Configuration map[string]interface{} `json:"configuration,omitempty"`
}

// DriverStatus mirrors the host core.DriverStatus wire representation.
type DriverStatus struct {
	Connected bool             `json:"connected"`
	LastError string           `json:"lastError"`
	LastTime  time.Time        `json:"lastTime"`
	Stats     map[string]int64 `json:"stats,omitempty"`
}

// NorthMessage mirrors the host core.NorthMessage wire representation.
type NorthMessage struct {
	GroupID       string                 `json:"groupId"`
	ProductID     string                 `json:"productId"`
	DeviceID      string                 `json:"deviceId"`
	Type          string                 `json:"type"`
	Timestamp     time.Time              `json:"timestamp"`
	Payload       map[string]interface{} `json:"payload"`
	BindingConfig map[string]interface{} `json:"bindingConfig,omitempty"`
}

// NorthState mirrors the host core.NorthState wire representation.
type NorthState struct {
	Connected bool             `json:"connected"`
	LastError string           `json:"lastError"`
	Stats     map[string]int64 `json:"stats,omitempty"`
}

// NorthCommand mirrors the host core.NorthCommand wire representation.
type NorthCommand struct {
	ID         string                 `json:"id"`
	NorthAppID string                 `json:"northAppId,omitempty"`
	GroupID    string                 `json:"groupId"`
	ProductID  string                 `json:"productId"`
	DeviceID   string                 `json:"deviceId"`
	Type       string                 `json:"type"`
	Payload    map[string]interface{} `json:"payload"`
}

// NorthCommandReply mirrors the host core.NorthCommandReply wire representation.
type NorthCommandReply struct {
	ID      string                 `json:"id"`
	Code    int                    `json:"code"`
	Message string                 `json:"message"`
	Payload map[string]interface{} `json:"payload"`
}

// Float64Ptr returns a pointer to v for optional ConfigField Min/Max/Step bounds.
func Float64Ptr(v float64) *float64 { return &v }
