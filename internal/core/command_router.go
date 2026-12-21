package core

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

func (r *Runner) executeNorthCommand(ctx context.Context, cmd NorthCommand) (NorthCommandReply, error) {
	groups, unauthorized := r.commandTargets(cmd)
	if unauthorized {
		return NorthCommandReply{ID: cmd.ID, Code: 403, Message: "device group is not bound to this north app"}, nil
	}
	if len(groups) == 0 {
		return NorthCommandReply{ID: cmd.ID, Code: 404, Message: "device group not running"}, nil
	}
	if len(groups) == 1 {
		cmd.GroupID = groups[0].group.ID
		if cmd.ProductID == "" {
			cmd.ProductID = groups[0].group.Device.ProductID
		}
	}

	switch cmd.Type {
	case "read-property":
		return r.readNorthProperties(ctx, cmd, groups)
	case "write-property":
		return r.writeNorthProperties(ctx, cmd, groups)
	case "invoke-function":
		if len(groups) != 1 {
			return NorthCommandReply{ID: cmd.ID, Code: 409, Message: "ambiguous device group"}, nil
		}
		return r.invokeNorthFunction(ctx, cmd, groups[0])
	default:
		return NorthCommandReply{ID: cmd.ID, Code: 400, Message: "unsupported command: " + cmd.Type}, nil
	}
}

// commandTargets 在指定了 GroupID 时只返回那一组。否则返回全部匹配同一子设备的采集组，并按组 ID 排序。
func (r *Runner) commandTargets(cmd NorthCommand) ([]*groupRuntime, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if cmd.GroupID != "" {
		target := r.groups[cmd.GroupID]
		if target != nil && cmd.NorthAppID != "" {
			if _, bound := findGroupBinding(target.group, cmd.NorthAppID); !bound {
				return nil, true
			}
		}
		if target == nil {
			return nil, false
		}
		return []*groupRuntime{target}, false
	}
	matched := make([]*groupRuntime, 0)
	for _, gr := range r.groups {
		if gr == nil || !matchGroupCommandTarget(gr.group, cmd) {
			continue
		}
		matched = append(matched, gr)
	}
	sort.Slice(matched, func(i, j int) bool {
		return matched[i].group.ID < matched[j].group.ID
	})
	return matched, false
}

type tagOwner struct {
	group *groupRuntime
	tag   Tag
}

func ownersForTagName(groups []*groupRuntime, name string) []tagOwner {
	owners := make([]tagOwner, 0, 1)
	for _, gr := range groups {
		if gr == nil || gr.group == nil {
			continue
		}
		tag, ok := findTagByName(gr.group.Tags, name)
		if !ok {
			continue
		}
		owners = append(owners, tagOwner{group: gr, tag: tag})
	}
	return owners
}

func (r *Runner) readNorthProperties(ctx context.Context, cmd NorthCommand, groups []*groupRuntime) (NorthCommandReply, error) {
	readCtx, cancel := context.WithTimeout(ctx, r.readTimeout)
	defer cancel()
	names := toStringSlice(cmd.Payload["properties"])
	explicit := len(names) > 0
	if !explicit {
		seen := map[string]struct{}{}
		for _, gr := range groups {
			for _, tag := range gr.group.Tags {
				if _, ok := seen[tag.Name]; ok {
					continue
				}
				seen[tag.Name] = struct{}{}
				names = append(names, tag.Name)
			}
		}
		sort.Strings(names)
	}
	reads := make([]tagOwner, 0, len(names))
	for _, name := range names {
		owners := ownersForTagName(groups, name)
		if len(owners) == 0 {
			if explicit {
				return NorthCommandReply{ID: cmd.ID, Code: 404, Message: "tag not found: " + name}, nil
			}
			continue
		}
		if len(owners) > 1 {
			return NorthCommandReply{ID: cmd.ID, Code: 409, Message: "ambiguous tag: " + name}, nil
		}
		if !explicit && owners[0].tag.Access == AccessWO {
			continue
		}
		reads = append(reads, owners[0])
	}
	properties := make(map[string]interface{}, len(reads))
	for _, owner := range reads {
		value, err := r.ReadTag(readCtx, owner.group.group.ID, owner.tag.ID)
		if err != nil {
			return NorthCommandReply{ID: cmd.ID, Code: 500, Message: err.Error()}, nil
		}
		if value.Quality != QualityGood {
			message := value.Error
			if message == "" {
				message = "tag quality is not good: " + string(value.Quality)
			}
			return NorthCommandReply{ID: cmd.ID, Code: 500, Message: message}, nil
		}
		properties[owner.tag.Name] = value.Value
	}
	return NorthCommandReply{ID: cmd.ID, Code: 0, Message: "success", Payload: properties}, nil
}

func (r *Runner) writeNorthProperties(ctx context.Context, cmd NorthCommand, groups []*groupRuntime) (NorthCommandReply, error) {
	properties, ok := cmd.Payload["properties"].(map[string]interface{})
	if !ok {
		return NorthCommandReply{ID: cmd.ID, Code: 400, Message: "invalid properties"}, nil
	}
	byGroup := map[string][]string{}
	groupOrder := make([]string, 0)
	for name := range properties {
		owners := ownersForTagName(groups, name)
		if len(owners) == 0 {
			return NorthCommandReply{ID: cmd.ID, Code: 404, Message: "tag not found: " + name}, nil
		}
		if len(owners) > 1 {
			return NorthCommandReply{ID: cmd.ID, Code: 409, Message: "ambiguous tag: " + name}, nil
		}
		if owners[0].tag.Access == AccessRO {
			return NorthCommandReply{ID: cmd.ID, Code: 403, Message: "tag is read-only: " + name}, nil
		}
		groupID := owners[0].group.group.ID
		if _, exists := byGroup[groupID]; !exists {
			groupOrder = append(groupOrder, groupID)
		}
		byGroup[groupID] = append(byGroup[groupID], name)
	}
	sort.Strings(groupOrder)
	writeCtx, cancel := context.WithTimeout(ctx, r.writeTimeout)
	defer cancel()
	for _, groupID := range groupOrder {
		names := byGroup[groupID]
		sort.Strings(names)
		gr := findCommandGroup(groups, groupID)
		if gr == nil {
			return NorthCommandReply{ID: cmd.ID, Code: 404, Message: "device group not running"}, nil
		}
		if len(names) > 1 {
			if err := r.writeTagsByNames(writeCtx, groupID, names, properties); err != nil {
				return NorthCommandReply{ID: cmd.ID, Code: 500, Message: err.Error()}, nil
			}
			continue
		}
		tag, _ := findTagByName(gr.group.Tags, names[0])
		if err := r.WriteTag(writeCtx, groupID, tag.ID, properties[names[0]]); err != nil {
			return NorthCommandReply{ID: cmd.ID, Code: 500, Message: err.Error()}, nil
		}
	}
	return NorthCommandReply{ID: cmd.ID, Code: 0, Message: "success", Payload: properties}, nil
}

func findCommandGroup(groups []*groupRuntime, groupID string) *groupRuntime {
	for _, gr := range groups {
		if gr != nil && gr.group != nil && gr.group.ID == groupID {
			return gr
		}
	}
	return nil
}

func (r *Runner) invokeNorthFunction(ctx context.Context, cmd NorthCommand, target *groupRuntime) (NorthCommandReply, error) {
	functionID, _ := cmd.Payload["functionId"].(string)
	if functionID == "" {
		return NorthCommandReply{ID: cmd.ID, Code: 400, Message: "functionId is required"}, nil
	}
	connRt := target.connection()
	if connRt == nil || connRt.driver == nil {
		return NorthCommandReply{ID: cmd.ID, Code: 503, Message: "connection not running"}, nil
	}
	invoker, ok := connRt.driver.(FunctionInvoker)
	if !ok || !r.driverSupports(connRt, "function") {
		return NorthCommandReply{ID: cmd.ID, Code: 400, Message: "driver does not support function invocation"}, nil
	}
	invokeCtx, cancel := context.WithTimeout(ctx, r.writeTimeout)
	defer cancel()
	if err := connRt.acquire(invokeCtx); err != nil {
		return NorthCommandReply{ID: cmd.ID, Code: 500, Message: err.Error()}, nil
	}
	output, err := invoker.InvokeFunction(invokeCtx, functionID, cmd.Payload["inputs"])
	connRt.release()
	if err != nil {
		return NorthCommandReply{ID: cmd.ID, Code: 500, Message: err.Error()}, nil
	}
	return NorthCommandReply{
		ID:      cmd.ID,
		Code:    0,
		Message: "success",
		Payload: map[string]interface{}{"output": output},
	}, nil
}

func matchGroupCommandTarget(g *Group, cmd NorthCommand) bool {
	if g == nil {
		return false
	}
	if cmd.NorthAppID != "" {
		binding, bound := findGroupBinding(g, cmd.NorthAppID)
		if !bound {
			return false
		}
		devID := g.Device.DeviceID
		prodID := g.Device.ProductID
		if binding.Config != nil {
			if d, _ := binding.Config["deviceId"].(string); d != "" {
				devID = d
			}
			if p, _ := binding.Config["productId"].(string); p != "" {
				prodID = p
			}
		}
		return devID == cmd.DeviceID && (cmd.ProductID == "" || prodID == cmd.ProductID)
	}
	return g.Device.DeviceID == cmd.DeviceID && (cmd.ProductID == "" || g.Device.ProductID == cmd.ProductID)
}

func (r *Runner) writeTagsByNames(ctx context.Context, groupID string, names []string, values map[string]interface{}) error {
	writes := make(map[string]interface{}, len(names))
	r.mu.RLock()
	gr := r.groups[groupID]
	r.mu.RUnlock()
	if gr == nil {
		return errors.New("group not running")
	}
	for _, name := range names {
		tag, exists := findTagByName(gr.group.Tags, name)
		if !exists {
			return errors.New("tag not found: " + name)
		}
		writes[tag.ID] = values[name]
	}
	results := r.WriteTags(ctx, groupID, writes)
	var errs []string
	for _, res := range results {
		if res.Error != nil {
			errs = append(errs, res.TagID+": "+res.Error.Error())
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

func findTagByName(tags []Tag, name string) (Tag, bool) {
	for _, tag := range tags {
		if tag.Name == name {
			return tag, true
		}
	}
	return Tag{}, false
}

// mergeGroupConfig 为一次读写构造点位快照，不修改 Group 内共享的 Tag.Config map。
func mergeGroupConfig(tags []Tag, groupConfig map[string]interface{}) []Tag {
	out := make([]Tag, len(tags))
	for i := range tags {
		out[i] = tags[i]
		out[i].Config = make(map[string]interface{}, len(tags[i].Config)+len(groupConfig))
		for key, value := range groupConfig {
			out[i].Config[key] = value
		}
		for key, value := range tags[i].Config {
			out[i].Config[key] = value
		}
	}
	return out
}

func toStringSlice(value interface{}) []string {
	switch values := value.(type) {
	case []string:
		return values
	case []interface{}:
		out := make([]string, 0, len(values))
		for _, value := range values {
			if text, ok := value.(string); ok {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}

// ReadTag 主动读单个点位（供 Web API 或下行读指令调用）。
func (r *Runner) ReadTag(ctx context.Context, groupID, tagID string) (TagValue, error) {
	r.mu.RLock()
	gr, ok := r.groups[groupID]
	r.mu.RUnlock()
	if !ok {
		return TagValue{}, errors.New("group not running")
	}
	connRt := gr.connection()
	if connRt == nil {
		return TagValue{}, errors.New("connection not running")
	}
	reader, ok := connRt.driver.(TagReader)
	if !ok || !r.driverSupports(connRt, "read") {
		return TagValue{}, errors.New("driver does not support tag reads")
	}

	for _, t := range mergeGroupConfig(gr.group.Tags, gr.group.Config) {
		if t.ID == tagID {
			if t.Access == AccessWO {
				return TagValue{}, ErrTagWriteOnly
			}

			if err := connRt.acquire(ctx); err != nil {
				return TagValue{}, err
			}
			values, err := reader.ReadTags(ctx, []Tag{t})
			connRt.release()

			if err != nil {
				return TagValue{Quality: QualityBad, Error: err.Error()}, err
			}
			if len(values) == 0 {
				return TagValue{Quality: QualityBad, Error: "empty result"}, errors.New("empty result")
			}
			tv := values[0]
			if tv.TagID == "" {
				tv.TagID = t.ID
			}
			if tv.Name == "" {
				tv.Name = t.Name
			}
			if tv.Time.IsZero() {
				tv.Time = time.Now()
			}
			if tv.Quality == "" {
				tv.Quality = QualityGood
			}
			tv, _ = r.pipeline.TransformRead(groupID, t, tv)
			r.cacheValue(groupID, tv)
			return tv, nil
		}
	}
	return TagValue{}, errors.New("tag not found")
}

const (
	// MinPulseDurationMs 最小脉冲保持时长（毫秒）。
	MinPulseDurationMs = 10
	// MaxPulseDurationMs 最大脉冲保持时长（毫秒）。
	MaxPulseDurationMs = 60000
)

// WriteOptions 描述单点位主动写入时的可选控制行为（通用能力）。
type WriteOptions struct {
	ReadBack   bool        `json:"readBack"`
	PulseMs    int         `json:"pulseMs"`
	PulseReset interface{} `json:"pulseReset"`
}

// WriteResult 描述单点位主动写入的执行结果（含可选脉冲复位值与回读快照）。
type WriteResult struct {
	TagID       string      `json:"tagId"`
	Written     bool        `json:"written"`
	Value       interface{} `json:"value"`
	PulseMs     int         `json:"pulseMs,omitempty"`
	ResetValue  interface{} `json:"resetValue,omitempty"`
	ReadBack    *TagValue   `json:"readBack,omitempty"`
	ReadBackErr string      `json:"readBackError,omitempty"`
}

func validateTagWriteBounds(t Tag, value interface{}) error {
	if t.WriteMin == nil && t.WriteMax == nil {
		return nil
	}
	num, ok := asFloat64(value)
	if !ok {
		return nil
	}
	if t.WriteMin != nil && num < *t.WriteMin {
		return fmt.Errorf("%w: %v < min %v", ErrWriteOutOfRange, num, *t.WriteMin)
	}
	if t.WriteMax != nil && num > *t.WriteMax {
		return fmt.Errorf("%w: %v > max %v", ErrWriteOutOfRange, num, *t.WriteMax)
	}
	return nil
}

func resolvePulseResetValue(t Tag, value interface{}, explicit interface{}) (interface{}, error) {
	if explicit != nil {
		return explicit, nil
	}
	if b, ok := value.(bool); ok {
		return !b, nil
	}
	if t.Type == TypeBool {
		switch v := value.(type) {
		case string:
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "true", "1", "yes", "on":
				return false, nil
			case "false", "0", "no", "off":
				return true, nil
			}
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
			if n, ok := asFloat64(v); ok {
				return n == 0, nil
			}
		}
		return false, nil
	}
	if _, ok := asFloat64(value); ok {
		return float64(0), nil
	}
	return nil, fmt.Errorf("%w: pulseReset is required for tag type %s", ErrInvalidWriteOptions, t.Type)
}

func (r *Runner) lookupRunningGroupTag(groupID, tagID string) (*groupRuntime, Tag, error) {
	r.mu.RLock()
	gr, ok := r.groups[groupID]
	r.mu.RUnlock()
	if !ok {
		return nil, Tag{}, errors.New("group not running")
	}
	for _, t := range mergeGroupConfig(gr.group.Tags, gr.group.Config) {
		if t.ID == tagID {
			return gr, t, nil
		}
	}
	return gr, Tag{}, errors.New("tag not found")
}

// WriteTagWithOptions 主动写单个点位，并支持脉冲保持后自动复位与写后立即回读推送 SSE/EventBus。
func (r *Runner) WriteTagWithOptions(ctx context.Context, groupID, tagID string, value interface{}, opts WriteOptions) (WriteResult, error) {
	if opts.PulseMs < 0 || (opts.PulseMs > 0 && (opts.PulseMs < MinPulseDurationMs || opts.PulseMs > MaxPulseDurationMs)) {
		return WriteResult{}, fmt.Errorf("%w: pulseMs must be 0 or within [%d, %d]", ErrInvalidWriteOptions, MinPulseDurationMs, MaxPulseDurationMs)
	}
	gr, t, err := r.lookupRunningGroupTag(groupID, tagID)
	if err != nil {
		return WriteResult{}, err
	}
	if t.Access == AccessRO {
		return WriteResult{}, ErrTagReadOnly
	}
	if err := validateTagWriteBounds(t, value); err != nil {
		return WriteResult{}, err
	}

	var resetVal interface{}
	if opts.PulseMs > 0 {
		resetVal, err = resolvePulseResetValue(t, value, opts.PulseReset)
		if err != nil {
			return WriteResult{}, err
		}
		if err := validateTagWriteBounds(t, resetVal); err != nil {
			return WriteResult{}, fmt.Errorf("pulse reset value invalid: %w", err)
		}
	}

	if err := r.WriteTag(ctx, groupID, tagID, value); err != nil {
		return WriteResult{}, err
	}

	res := WriteResult{
		TagID:   tagID,
		Written: true,
		Value:   value,
	}

	if opts.PulseMs > 0 {
		res.PulseMs = opts.PulseMs
		res.ResetValue = resetVal

		writeTimeout := r.writeTimeout
		if writeTimeout <= 0 {
			writeTimeout = 3 * time.Second
		}

		timer := time.NewTimer(time.Duration(opts.PulseMs) * time.Millisecond)
		defer timer.Stop()

		cancelled := false
		select {
		case <-timer.C:
		case <-ctx.Done():
			cancelled = true
		}

		// 安全保障：即使请求上下文在脉冲保持期间被取消，仍使用独立超时上下文尝试复位。
		resetCtx, cancelReset := context.WithTimeout(context.Background(), writeTimeout)
		resetErr := r.WriteTag(resetCtx, groupID, tagID, resetVal)
		cancelReset()
		if cancelled {
			if resetErr != nil {
				return res, fmt.Errorf("pulse canceled (%w); reset failed: %v", ctx.Err(), resetErr)
			}
			return res, ctx.Err()
		}
		if resetErr != nil {
			return res, fmt.Errorf("pulse reset write failed: %w", resetErr)
		}
	}

	if opts.ReadBack && t.Access != AccessWO {
		readTimeout := r.readTimeout
		if readTimeout <= 0 {
			readTimeout = 3 * time.Second
		}
		prevVals := r.valueCache.GetGroupValues(groupID)
		prev, hadPrev := prevVals[tagID]

		rbCtx, cancelRB := context.WithTimeout(ctx, readTimeout)
		tv, rbErr := r.ReadTag(rbCtx, groupID, tagID)
		cancelRB()
		if rbErr != nil {
			res.ReadBackErr = rbErr.Error()
		} else {
			res.ReadBack = &tv
			now := tv.Time
			if now.IsZero() {
				now = time.Now()
			}
			var reportVals, changes []TagValue
			if tv.Quality == QualityGood {
				reportVals = []TagValue{tv}
			}
			if !hadPrev || !equalValue(prev, tv) {
				changes = []TagValue{tv}
			}
			batch := SampleBatch{
				GroupID:      gr.group.ID,
				ConnectionID: gr.group.ConnectionID,
				Driver:       gr.group.Driver,
				GroupName:    gr.group.Name,
				Device:       gr.group.Device,
				Bindings:     resolveGroupBindings(gr.group),
				Values:       []TagValue{tv},
				ReportValues: reportVals,
				Changes:      changes,
				Timestamp:    now,
			}
			r.eventBus.Publish("group/data/"+gr.group.ID, Event{
				Topic:     "group/data/" + gr.group.ID,
				Type:      "batch",
				Timestamp: now,
				Payload:   batch,
			})
		}
	}

	return res, nil
}

// WriteTag 主动写单个点位（供 Web API、规则引擎或北向指令调用）。
func (r *Runner) WriteTag(ctx context.Context, groupID, tagID string, value interface{}) error {
	r.mu.RLock()
	gr, ok := r.groups[groupID]
	r.mu.RUnlock()
	if !ok {
		return errors.New("group not running")
	}
	connRt := gr.connection()
	if connRt == nil {
		return errors.New("connection not running")
	}
	writer, ok := connRt.driver.(TagWriter)
	if !ok || !r.driverSupports(connRt, "write") {
		return errors.New("driver does not support tag writes")
	}

	for _, t := range mergeGroupConfig(gr.group.Tags, gr.group.Config) {
		if t.ID == tagID {
			if t.Access == AccessRO {
				return ErrTagReadOnly
			}
			if err := validateTagWriteBounds(t, value); err != nil {
				return err
			}
			transformed := r.pipeline.TransformWrite(t, value)

			if err := connRt.acquire(ctx); err != nil {
				return err
			}
			err := writer.WriteTag(ctx, t, transformed)
			connRt.release()
			return err
		}
	}
	return errors.New("tag not found")
}

// WriteTags 批量写入多个点位，支持 BatchTagWriter 的驱动将自动合并批量写请求。
func (r *Runner) WriteTags(ctx context.Context, groupID string, tagValues map[string]interface{}) []TagWriteResult {
	r.mu.RLock()
	gr, ok := r.groups[groupID]
	r.mu.RUnlock()
	if !ok {
		return []TagWriteResult{{Error: errors.New("group not running")}}
	}
	connRt := gr.connection()
	if connRt == nil {
		return []TagWriteResult{{Error: errors.New("connection not running")}}
	}
	if !r.driverSupports(connRt, "write") {
		return []TagWriteResult{{Error: errors.New("driver does not support tag writes")}}
	}

	merged := mergeGroupConfig(gr.group.Tags, gr.group.Config)
	tagByID := make(map[string]Tag, len(merged))
	for _, t := range merged {
		tagByID[t.ID] = t
	}

	var (
		batch []TagWrite
		out   []TagWriteResult
	)
	for id, val := range tagValues {
		t, exists := tagByID[id]
		if !exists {
			out = append(out, TagWriteResult{TagID: id, Error: errors.New("tag not found")})
			continue
		}
		if t.Access == AccessRO {
			out = append(out, TagWriteResult{TagID: id, Error: ErrTagReadOnly})
			continue
		}
		if err := validateTagWriteBounds(t, val); err != nil {
			out = append(out, TagWriteResult{TagID: id, Error: err})
			continue
		}
		batch = append(batch, TagWrite{Tag: t, Value: r.pipeline.TransformWrite(t, val)})
	}
	if len(batch) == 0 {
		return out
	}

	if batchWriter, ok := connRt.driver.(BatchTagWriter); ok {
		if err := connRt.acquire(ctx); err != nil {
			for _, w := range batch {
				out = append(out, TagWriteResult{TagID: w.Tag.ID, Error: err})
			}
			return out
		}
		res := batchWriter.WriteTags(ctx, batch)
		connRt.release()
		return append(out, res...)
	}

	writer, ok := connRt.driver.(TagWriter)
	if !ok {
		for _, w := range batch {
			out = append(out, TagWriteResult{TagID: w.Tag.ID, Error: errors.New("driver does not support tag writes")})
		}
		return out
	}
	if err := connRt.acquire(ctx); err != nil {
		for _, w := range batch {
			out = append(out, TagWriteResult{TagID: w.Tag.ID, Error: err})
		}
		return out
	}
	defer connRt.release()
	for _, w := range batch {
		out = append(out, TagWriteResult{TagID: w.Tag.ID, Error: writer.WriteTag(ctx, w.Tag, w.Value)})
	}
	return out
}
