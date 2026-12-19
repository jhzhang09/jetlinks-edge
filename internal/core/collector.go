package core

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"time"

	"go.uber.org/zap"
)

// 采集调度负责准备采集组、按周期读点，并把样本交给流水线和事件总线。
// 北向投递在 north_manager.go，下行命令在 command_router.go。

func (r *Runner) startGroup(ctx context.Context, g *Group) error {
	connRt, err := r.prepareGroup(ctx, g)
	if err != nil {
		return err
	}
	return r.startPreparedGroup(ctx, g, connRt)
}

func (r *Runner) prepareGroup(ctx context.Context, g *Group) (*connectionRuntime, error) {
	if err := g.UnmarshalConfig(); err != nil {
		return nil, err
	}
	g.Interval = time.Duration(g.IntervalMs) * time.Millisecond
	if g.Interval <= 0 {
		g.Interval = time.Second
	}
	if loader, ok := r.store.(BindingLoader); ok && len(g.Bindings) == 0 {
		if bindings, err := loader.ListBindings(ctx, g.ID, ""); err == nil && len(bindings) > 0 {
			g.Bindings = bindings
		}
	}

	r.mu.RLock()
	connRt, connExists := r.connections[g.ConnectionID]
	r.mu.RUnlock()
	if !connExists || connRt == nil {
		return nil, fmt.Errorf("group %s references a non-running connection: %s", g.ID, g.ConnectionID)
	}
	if g.Driver == "" && connRt.conn != nil {
		g.Driver = connRt.conn.Driver
	}

	tags, err := r.store.ListTagsByGroup(ctx, g.ID)
	if err != nil {
		return nil, fmt.Errorf("list tags: %w", err)
	}
	g.Tags = toTagSlice(tags)
	return connRt, nil
}

func (r *Runner) startPreparedGroup(ctx context.Context, g *Group, connRt *connectionRuntime) error {
	grpCtx, cancel := context.WithCancel(ctx)
	gr := &groupRuntime{
		group:  g,
		connRt: connRt,
		cancel: cancel,
	}

	r.mu.Lock()
	gr.setNorthHandlers(r.lookupNorthsLocked(g.NorthAppID))
	r.mu.Unlock()

	r.registerGroupToNorths(g)

	if connRt != nil && connRt.driver != nil {
		if syncer, ok := connRt.driver.(GroupSyncer); ok {
			if err := syncer.SyncGroup(grpCtx, g, toTagPtrSlice(g.Tags)); err != nil {
				zap.L().Warn("driver SyncGroup failed",
					zap.String("groupId", g.ID),
					zap.String("connectionId", g.ConnectionID),
					zap.Error(err))
			}
		}
	}

	gr.wg.Add(1)
	r.mu.Lock()
	r.groups[g.ID] = gr
	r.mu.Unlock()

	go func() {
		defer gr.wg.Done()
		r.runGroup(grpCtx, gr)
	}()
	return nil
}

func (r *Runner) runGroup(ctx context.Context, gr *groupRuntime) {
	g := gr.group
	if strings.EqualFold(g.Mode, "subscribe") {
		zap.L().Info("group started in subscribe mode",
			zap.String("groupId", g.ID),
			zap.String("connectionId", g.ConnectionID))
		<-ctx.Done()
		zap.L().Info("group subscribe stopped", zap.String("groupId", g.ID))
		return
	}

	zap.L().Info("group collection started",
		zap.String("groupId", g.ID),
		zap.String("connectionId", g.ConnectionID),
		zap.Duration("interval", g.Interval))

	jitter := time.Duration(rand.Int63n(int64(g.Interval / 4)))
	timer := time.NewTimer(jitter)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			zap.L().Info("group collection stopped", zap.String("groupId", g.ID))
			return
		case <-timer.C:
			r.collectOnce(ctx, gr)
			timer.Reset(g.Interval)
		}
	}
}

func (r *Runner) collectOnce(ctx context.Context, gr *groupRuntime) {
	g := gr.group
	connRt := gr.connection()
	if connRt == nil {
		zap.L().Warn("group collect failed: physical connection runtime is nil", zap.String("groupId", g.ID))
		return
	}

	if len(g.Tags) == 0 {
		if err := connRt.acquire(ctx); err != nil {
			return
		}
		status := connRt.driver.Status()
		if !status.Connected {
			connCtx, connCancel := context.WithTimeout(ctx, 10*time.Second)
			err := connRt.driver.Connect(connCtx)
			connCancel()
			if err == nil {
				zap.L().Info("driver connected on tags-empty retry", zap.String("connectionId", connRt.conn.ID))
			}
		}
		connRt.release()
		return
	}

	tags := mergeGroupConfig(g.Tags, g.Config)
	reader, ok := connRt.driver.(TagReader)
	if !ok || !r.driverSupports(connRt, "polling") {
		zap.L().Warn("group collect skipped: driver does not support polling",
			zap.String("groupId", g.ID), zap.String("connectionId", connRt.conn.ID))
		return
	}
	if err := connRt.acquire(ctx); err != nil {
		return
	}
	defer connRt.release()
	select {
	case r.collectSem <- struct{}{}:
		defer func() { <-r.collectSem }()
	case <-ctx.Done():
		return
	}

	readCtx, cancel := context.WithTimeout(ctx, r.readTimeout)
	values, err := reader.ReadTags(readCtx, tags)
	cancel()

	if len(values) > len(tags) {
		values = values[:len(tags)]
	}
	for len(values) < len(tags) {
		tag := tags[len(values)]
		values = append(values, TagValue{
			TagID:   tag.ID,
			Name:    tag.Name,
			Quality: QualityBad,
			Error:   "driver returned incomplete result",
		})
	}
	r.publishGroupValues(gr, values, time.Now(), err)
}

func (r *Runner) publishGroupValues(gr *groupRuntime, values []TagValue, now time.Time, readErr error) {
	g := gr.group
	tagByID := make(map[string]Tag, len(g.Tags))
	for _, t := range g.Tags {
		tagByID[t.ID] = t
	}

	transformed := make([]TagValue, len(values))
	reportVals := make([]TagValue, 0, len(values))
	changes := make([]TagValue, 0, len(values))

	for i, v := range values {
		var tag Tag
		if i < len(g.Tags) && (v.TagID == "" || v.TagID == g.Tags[i].ID) {
			tag = g.Tags[i]
		} else if found, ok := tagByID[v.TagID]; ok {
			tag = found
		} else {
			tag = Tag{ID: v.TagID, Name: v.Name}
		}

		if v.TagID == "" {
			v.TagID = tag.ID
		}
		if v.Name == "" {
			v.Name = tag.Name
		}
		if v.Time.IsZero() {
			v.Time = now
		}
		if readErr != nil {
			v.Quality = QualityBad
			v.Error = readErr.Error()
		} else if v.Quality == "" {
			v.Quality = QualityGood
		}

		tv, shouldReport := r.pipeline.TransformRead(g.ID, tag, v)
		transformed[i] = tv
		if shouldReport && tv.Quality == QualityGood {
			reportVals = append(reportVals, tv)
		}
		if r.updateCachedValue(g.ID, tv) {
			changes = append(changes, tv)
		}
	}

	gr.setLastRun(now)

	batch := SampleBatch{
		GroupID:      g.ID,
		ConnectionID: g.ConnectionID,
		Driver:       g.Driver,
		GroupName:    g.Name,
		Device:       g.Device,
		Bindings:     resolveGroupBindings(g),
		Values:       transformed,
		ReportValues: reportVals,
		Changes:      changes,
		Timestamp:    now,
	}
	r.eventBus.Publish("group/data/"+g.ID, Event{
		Topic:     "group/data/" + g.ID,
		Type:      "batch",
		Timestamp: now,
		Payload:   batch,
	})

	r.recordHistory(g.ID, transformed, now)

	if len(reportVals) == 0 {
		return
	}
	reportChanges := reportableValues(changes)
	topic := fmt.Sprintf("south/connection/%s/group/%s/values", g.ConnectionID, g.ID)
	r.eventBus.Publish(topic, Event{
		Topic:     topic,
		Type:      "values",
		Timestamp: now,
		Payload: NorthMessage{
			GroupID:   g.ID,
			ProductID: g.Device.ProductID,
			DeviceID:  g.Device.DeviceID,
			Type:      "property-report",
			Timestamp: now,
			Payload: map[string]interface{}{
				"properties": valuesToMap(reportVals),
				"changes":    valuesToMap(reportChanges),
			},
		},
	})
}
