package core

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// TemplateTag 描述设备模板中的标准化点位定义，应用到采集组时可附加地址偏移。
type TemplateTag struct {
	Name                string                 `json:"name"`
	Address             Address                `json:"address"`
	Type                DataType               `json:"type"`
	ByteOrder           string                 `json:"byteOrder,omitempty"`
	Bit                 int                    `json:"bit,omitempty"`
	Decimal             float64                `json:"decimal,omitempty"`
	Bias                float64                `json:"bias,omitempty"`
	Precision           int                    `json:"precision,omitempty"`
	Deadband            float64                `json:"deadband,omitempty"`
	ReportOnChange      bool                   `json:"reportOnChange,omitempty"`
	MinReportIntervalMs int                    `json:"minReportIntervalMs,omitempty"`
	ValueMap            map[string]string      `json:"valueMap,omitempty"`
	WriteMin            *float64               `json:"writeMin,omitempty"`
	WriteMax            *float64               `json:"writeMax,omitempty"`
	Access              Access                 `json:"access"`
	Description         string                 `json:"description,omitempty"`
	Config              map[string]interface{} `json:"config,omitempty"`
}

// DeviceTemplate 表示可复用的设备物模型与点位模板。
type DeviceTemplate struct {
	ID          string                 `json:"id" gorm:"primaryKey;type:varchar(64)"`
	Name        string                 `json:"name" gorm:"type:varchar(128)"`
	Driver      string                 `json:"driver" gorm:"type:varchar(64);index"`
	Description string                 `json:"description" gorm:"type:varchar(512)"`
	GroupConfig map[string]interface{} `json:"groupConfig" gorm:"column:group_config_json;serializer:json"`
	Tags        []TemplateTag          `json:"tags" gorm:"column:tags_json;serializer:json"`
	CreatedAt   time.Time              `json:"createdAt"`
	UpdatedAt   time.Time              `json:"updatedAt"`
}

func cloneFloat64Ptr(v *float64) *float64 {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

// TemplateTagFromTag 从已有运行点位提取模板点位快照。
func TemplateTagFromTag(t Tag) TemplateTag {
	var cfgCopy map[string]interface{}
	if len(t.Config) > 0 {
		cfgCopy = cloneTemplateMap(t.Config)
	}
	var valMapCopy map[string]string
	if len(t.ValueMap) > 0 {
		valMapCopy = make(map[string]string, len(t.ValueMap))
		for k, v := range t.ValueMap {
			valMapCopy[k] = v
		}
	}
	return TemplateTag{
		Name:                t.Name,
		Address:             t.Address,
		Type:                t.Type,
		ByteOrder:           t.ByteOrder,
		Bit:                 t.Bit,
		Decimal:             t.Decimal,
		Bias:                t.Bias,
		Precision:           t.Precision,
		Deadband:            t.Deadband,
		ReportOnChange:      t.ReportOnChange,
		MinReportIntervalMs: t.MinReportIntervalMs,
		ValueMap:            valMapCopy,
		WriteMin:            cloneFloat64Ptr(t.WriteMin),
		WriteMax:            cloneFloat64Ptr(t.WriteMax),
		Access:              t.Access,
		Description:         t.Description,
		Config:              cfgCopy,
	}
}

// ToTag 将模板点位实例化为采集组下的 Tag，并对纯数字地址应用 addressOffset 偏移。
func (tt TemplateTag) ToTag(groupID, tagID string, addressOffset int) Tag {
	addr := applyAddressOffset(tt.Address, addressOffset)
	cfg := cloneTemplateMap(tt.Config)
	if _, hasAddr := cfg["address"]; hasAddr || addr != "" {
		cfg["address"] = string(addr)
	}
	var valMapCopy map[string]string
	if len(tt.ValueMap) > 0 {
		valMapCopy = make(map[string]string, len(tt.ValueMap))
		for k, v := range tt.ValueMap {
			valMapCopy[k] = v
		}
	}
	access := tt.Access
	if access == "" {
		access = AccessRO
	}
	return Tag{
		ID:                  tagID,
		GroupID:             groupID,
		Name:                tt.Name,
		Address:             addr,
		Type:                tt.Type,
		ByteOrder:           tt.ByteOrder,
		Bit:                 tt.Bit,
		Decimal:             tt.Decimal,
		Bias:                tt.Bias,
		Precision:           tt.Precision,
		Deadband:            tt.Deadband,
		ReportOnChange:      tt.ReportOnChange,
		MinReportIntervalMs: tt.MinReportIntervalMs,
		ValueMap:            valMapCopy,
		WriteMin:            cloneFloat64Ptr(tt.WriteMin),
		WriteMax:            cloneFloat64Ptr(tt.WriteMax),
		Access:              access,
		Description:         tt.Description,
		Config:              cfg,
	}
}

func cloneTemplateMap(src map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func applyAddressOffset(addr Address, offset int) Address {
	if offset == 0 {
		return addr
	}
	raw := strings.TrimSpace(string(addr))
	if len(raw) < 5 {
		return addr
	}
	for _, r := range raw {
		if r < '0' || r > '9' {
			return addr
		}
	}
	num, err := strconv.Atoi(raw)
	if err != nil || num+offset < 0 {
		return addr
	}
	next := num + offset
	width := len(raw)
	formatted := fmt.Sprintf("%0*d", width, next)
	return Address(formatted)
}
