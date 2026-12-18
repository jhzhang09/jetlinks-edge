package core

import (
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
)

type reportedTagState struct {
	value      interface{}
	quality    Quality
	errStr     string
	reportedAt time.Time
}

// Pipeline 对点位采集值和写入值执行统一的数据标准化处理：
//   - 读路径：Decimal/Bias 缩放 -> Precision 小数位修约 -> ValueMap 值映射 -> Deadband/ReportOnChange/MinReportIntervalMs 死区节流
//   - 写路径：反向 ValueMap 查找 -> (val - Bias) / Decimal 逆缩放
type Pipeline struct {
	mu   sync.Mutex
	last map[string]map[string]reportedTagState // groupID -> tagID -> last reported state
}

// NewPipeline 创建标准化数据处理流水线。
func NewPipeline() *Pipeline {
	return &Pipeline{
		last: map[string]map[string]reportedTagState{},
	}
}

// TransformRead 处理单个采集点位的读结果。
// 返回标准化后的 TagValue 以及是否应当纳入本轮上送（false 表示被死区/变化上报节流抑制）。
func (p *Pipeline) TransformRead(groupID string, tag Tag, tv TagValue) (TagValue, bool) {
	out := tv
	if out.TagID == "" {
		out.TagID = tag.ID
	}
	if out.Name == "" {
		out.Name = tag.Name
	}
	sampleTime := out.Time
	if sampleTime.IsZero() {
		sampleTime = time.Now()
		out.Time = sampleTime
	}

	if out.Quality != QualityGood {
		if out.Quality == "" {
			out.Quality = QualityBad
		}
		return p.recordAndFilter(groupID, tag, out, sampleTime)
	}

	// 1. 缩放：Decimal + Bias（若无任何有效变换参数，保持原始 Go 数值类型不变）
	hasScale := (tag.Decimal != 0 && tag.Decimal != 1) || tag.Bias != 0
	if hasScale {
		if f, ok := toNumericFloat64(out.Value); ok {
			factor := tag.Decimal
			if factor == 0 {
				factor = 1
			}
			out.Value = f*factor + tag.Bias
		}
	}

	// 2. 精度修约
	if tag.Precision > 0 {
		if f, ok := toNumericFloat64(out.Value); ok {
			prec := tag.Precision
			if prec > 12 {
				prec = 12
			}
			pow := math.Pow(10, float64(prec))
			out.Value = math.Round(f*pow) / pow
		}
	}

	// 3. 枚举值映射
	if len(tag.ValueMap) > 0 && out.Value != nil {
		if mapped, ok := lookupValueMap(tag.ValueMap, out.Value); ok {
			out.Value = mapped
		}
	}

	return p.recordAndFilter(groupID, tag, out, sampleTime)
}

func (p *Pipeline) recordAndFilter(groupID string, tag Tag, tv TagValue, sampleTime time.Time) (TagValue, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.last[groupID] == nil {
		p.last[groupID] = map[string]reportedTagState{}
	}
	prev, exists := p.last[groupID][tag.ID]

	if !tag.ReportOnChange {
		p.last[groupID][tag.ID] = reportedTagState{
			value:      tv.Value,
			quality:    tv.Quality,
			errStr:     tv.Error,
			reportedAt: sampleTime,
		}
		return tv, true
	}

	// 首次上报、质量变迁或异常信息变化始终透传
	if !exists || prev.quality != tv.Quality || (tv.Quality != QualityGood && prev.errStr != tv.Error) {
		p.last[groupID][tag.ID] = reportedTagState{
			value:      tv.Value,
			quality:    tv.Quality,
			errStr:     tv.Error,
			reportedAt: sampleTime,
		}
		return tv, true
	}

	// 非 Good 状态且状态未变：不重复噪声上报；Good 状态则判断死区或心跳周期
	if tv.Quality != QualityGood {
		return tv, false
	}

	if tag.MinReportIntervalMs > 0 {
		if sampleTime.Sub(prev.reportedAt) >= time.Duration(tag.MinReportIntervalMs)*time.Millisecond {
			p.last[groupID][tag.ID] = reportedTagState{
				value:      tv.Value,
				quality:    tv.Quality,
				errStr:     tv.Error,
				reportedAt: sampleTime,
			}
			return tv, true
		}
	}

	if withinDeadband(prev.value, tv.Value, tag.Deadband) {
		return tv, false
	}

	p.last[groupID][tag.ID] = reportedTagState{
		value:      tv.Value,
		quality:    tv.Quality,
		errStr:     tv.Error,
		reportedAt: sampleTime,
	}
	return tv, true
}

func withinDeadband(prevVal, curVal interface{}, deadband float64) bool {
	if deadband > 0 {
		pNum, pOK := toNumericFloat64(prevVal)
		cNum, cOK := toNumericFloat64(curVal)
		if pOK && cOK {
			return math.Abs(cNum-pNum) <= deadband
		}
	}
	return reflect.DeepEqual(prevVal, curVal)
}

// TransformWrite 对下发写入值执行反向映射和逆缩放，使上层工程量还原为底层设备原始量。
func (p *Pipeline) TransformWrite(tag Tag, val interface{}) interface{} {
	cur := val

	// 1. 反向 ValueMap
	if len(tag.ValueMap) > 0 && cur != nil {
		targetText := strings.TrimSpace(fmt.Sprintf("%v", cur))
		for rawKey, mappedVal := range tag.ValueMap {
			if mappedVal == targetText {
				cur = parseMappedRawKey(tag.Type, rawKey)
				break
			}
		}
	}

	// 2. 逆缩放：(val - Bias) / Decimal
	hasScale := (tag.Decimal != 0 && tag.Decimal != 1) || tag.Bias != 0
	if hasScale {
		if f, ok := toNumericFloat64(cur); ok {
			div := tag.Decimal
			if div == 0 {
				div = 1
			}
			return (f - tag.Bias) / div
		}
	}
	return cur
}

// ResetGroup 清除某个采集组在流水线中的状态记忆。
func (p *Pipeline) ResetGroup(groupID string) {
	p.mu.Lock()
	delete(p.last, groupID)
	p.mu.Unlock()
}

// ResetTag 清除单个点位在流水线中的状态记忆。
func (p *Pipeline) ResetTag(groupID, tagID string) {
	p.mu.Lock()
	if m := p.last[groupID]; m != nil {
		delete(m, tagID)
	}
	p.mu.Unlock()
}

func lookupValueMap(valueMap map[string]string, val interface{}) (string, bool) {
	key := formatValueKey(val)
	if mapped, ok := valueMap[key]; ok {
		return mapped, true
	}
	if f, ok := toNumericFloat64(val); ok && f == math.Trunc(f) {
		intKey := strconv.FormatInt(int64(f), 10)
		if mapped, ok := valueMap[intKey]; ok {
			return mapped, true
		}
	}
	return "", false
}

func formatValueKey(val interface{}) string {
	switch x := val.(type) {
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'g', -1, 32)
	default:
		return fmt.Sprintf("%v", val)
	}
}

func parseMappedRawKey(typ DataType, rawKey string) interface{} {
	trimmed := strings.TrimSpace(rawKey)
	switch typ {
	case TypeBool:
		if b, err := strconv.ParseBool(trimmed); err == nil {
			return b
		}
	case TypeInt16, TypeUInt16, TypeInt32, TypeUInt32, TypeInt64, TypeUInt64, TypeFloat32, TypeFloat64:
		if f, err := strconv.ParseFloat(trimmed, 64); err == nil {
			return f
		}
	}
	return rawKey
}

func toNumericFloat64(v interface{}) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int8:
		return float64(x), true
	case int16:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint8:
		return float64(x), true
	case uint16:
		return float64(x), true
	case uint32:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float32:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}
