package core

import "sync"

// ValueCache 线程安全地维护各采集组最近一次点位采集值，并检测值/质量变化。
type ValueCache struct {
	mu   sync.RWMutex
	vals map[string]map[string]TagValue
}

// NewValueCache 创建空的点位值缓存。
func NewValueCache() *ValueCache {
	return &ValueCache{vals: map[string]map[string]TagValue{}}
}

func newValueCacheFromMap(backing map[string]map[string]TagValue) *ValueCache {
	if backing == nil {
		backing = map[string]map[string]TagValue{}
	}
	return &ValueCache{vals: backing}
}

// Update 写入单点值；若相对上次缓存发生了数值或质量变化则返回 true。
func (vc *ValueCache) Update(groupID string, v TagValue) bool {
	vc.mu.Lock()
	defer vc.mu.Unlock()
	if vc.vals[groupID] == nil {
		vc.vals[groupID] = map[string]TagValue{}
	}
	old, exists := vc.vals[groupID][v.TagID]
	vc.vals[groupID][v.TagID] = v
	return !exists || !equalValue(old, v)
}

// UpdateBatch 批量更新点位缓存，并返回发生变化的那部分点位。
func (vc *ValueCache) UpdateBatch(groupID string, values []TagValue) []TagValue {
	vc.mu.Lock()
	defer vc.mu.Unlock()
	if vc.vals[groupID] == nil {
		vc.vals[groupID] = map[string]TagValue{}
	}
	m := vc.vals[groupID]
	changes := make([]TagValue, 0, len(values))
	for _, v := range values {
		old, exists := m[v.TagID]
		m[v.TagID] = v
		if !exists || !equalValue(old, v) {
			changes = append(changes, v)
		}
	}
	return changes
}

// GetGroupValues 返回指定采集组全部点位最近值的拷贝。
func (vc *ValueCache) GetGroupValues(groupID string) map[string]TagValue {
	vc.mu.RLock()
	defer vc.mu.RUnlock()
	m, ok := vc.vals[groupID]
	if !ok {
		return map[string]TagValue{}
	}
	out := make(map[string]TagValue, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// GetTagValue 查询指定点位最近值。
func (vc *ValueCache) GetTagValue(groupID, tagID string) (TagValue, bool) {
	vc.mu.RLock()
	defer vc.mu.RUnlock()
	m, ok := vc.vals[groupID]
	if !ok {
		return TagValue{}, false
	}
	v, exists := m[tagID]
	return v, exists
}

// GetAllLatest 返回所有采集组最近值快照。
func (vc *ValueCache) GetAllLatest() map[string]map[string]TagValue {
	vc.mu.RLock()
	defer vc.mu.RUnlock()
	out := make(map[string]map[string]TagValue, len(vc.vals))
	for gid, m := range vc.vals {
		copied := make(map[string]TagValue, len(m))
		for k, v := range m {
			copied[k] = v
		}
		out[gid] = copied
	}
	return out
}

// DeleteGroup 清除指定采集组的缓存值。
func (vc *ValueCache) DeleteGroup(groupID string) {
	vc.mu.Lock()
	delete(vc.vals, groupID)
	vc.mu.Unlock()
}
