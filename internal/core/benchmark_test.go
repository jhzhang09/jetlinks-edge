package core

import (
	"path/filepath"
	"testing"
	"time"
)

func BenchmarkDiskQueueEnqueue(b *testing.B) {
	q, err := OpenDiskQueue(filepath.Join(b.TempDir(), "bench.db"), 128*1024*1024)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = q.Close() }()

	msg := NorthMessage{
		GroupID:   "bench-group",
		ProductID: "prod-1",
		DeviceID:  "dev-1",
		Type:      "property-report",
		Timestamp: time.Now(),
		Payload:   map[string]interface{}{"properties": map[string]interface{}{"temp": 25.4, "pressure": 101.3}},
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := q.Enqueue(msg); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDiskQueueEnqueueWithEviction(b *testing.B) {
	q, err := OpenDiskQueue(filepath.Join(b.TempDir(), "bench-evict.db"), 4096)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = q.Close() }()

	msg := NorthMessage{
		GroupID:   "bench-group",
		DeviceID:  "dev-1",
		Type:      "property-report",
		Timestamp: time.Now(),
		Payload:   map[string]interface{}{"properties": map[string]interface{}{"temp": 25.4}},
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := q.Enqueue(msg); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkPipelineProcess(b *testing.B) {
	p := NewPipeline()
	tag := Tag{
		ID:             "t1",
		Name:           "temp",
		Decimal:        0.1,
		Bias:           -2.0,
		Precision:      2,
		Deadband:       0.5,
		ReportOnChange: true,
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tv := TagValue{
			TagID:   "t1",
			Name:    "temp",
			Value:   200 + (i % 20),
			Quality: QualityGood,
			Time:    time.Now(),
		}
		_, _ = p.TransformRead("g1", tag, tv)
	}
}

func BenchmarkValueCacheSetGet(b *testing.B) {
	vc := NewValueCache()
	tv := TagValue{TagID: "t1", Name: "temp", Value: 42.5, Quality: QualityGood}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tv.Value = float64(i)
		vc.Update("g1", tv)
		_, _ = vc.GetTagValue("g1", "t1")
	}
}

func BenchmarkEventBusPublish(b *testing.B) {
	eb := NewEventBus()
	ch, unsub := eb.Subscribe("group/data/#", 1024)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ch:
			case <-stop:
				return
			}
		}
	}()
	ev := Event{
		Topic:     "group/data/g1",
		Type:      "values",
		Timestamp: time.Now(),
		Payload:   SampleBatch{GroupID: "g1"},
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		eb.Publish("group/data/g1", ev)
	}
	b.StopTimer()
	unsub()
	close(stop)
	<-done
}
