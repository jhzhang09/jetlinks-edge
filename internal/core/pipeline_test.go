package core

import (
	"testing"
	"time"
)

func TestPipelineTransformReadAndWrite(t *testing.T) {
	p := NewPipeline()

	// Scale + Bias + Precision round trip
	tag := Tag{
		ID:        "temp",
		Name:      "temperature",
		Type:      TypeInt16,
		Decimal:   0.1,
		Bias:      -5.0,
		Precision: 2,
	}
	tv, report := p.TransformRead("g1", tag, TagValue{Value: int16(286), Quality: QualityGood, Time: time.Now()})
	if !report {
		t.Fatal("expected report=true when ReportOnChange=false")
	}
	if tv.Value != 23.6 {
		t.Fatalf("TransformRead value = %#v, want 23.6", tv.Value)
	}

	rawWrite := p.TransformWrite(tag, 23.6)
	rawFloat, ok := rawWrite.(float64)
	if !ok || rawFloat < 285.999 || rawFloat > 286.001 {
		t.Fatalf("TransformWrite value = %#v, want ~286", rawWrite)
	}

	// Untouched raw scalar type when no scale/bias/precision
	plain := Tag{ID: "plain", Name: "plain", Type: TypeInt16}
	tvPlain, report := p.TransformRead("g1", plain, TagValue{Value: int16(42), Quality: QualityGood, Time: time.Now()})
	if !report || tvPlain.Value != int16(42) {
		t.Fatalf("expected int16(42) preserved, got %#v (%T)", tvPlain.Value, tvPlain.Value)
	}

	// ValueMap forward and reverse
	enumTag := Tag{
		ID:   "state",
		Name: "state",
		Type: TypeInt16,
		ValueMap: map[string]string{
			"0": "idle",
			"1": "running",
		},
	}
	mapped, _ := p.TransformRead("g1", enumTag, TagValue{Value: int16(1), Quality: QualityGood, Time: time.Now()})
	if mapped.Value != "running" {
		t.Fatalf("expected ValueMap 'running', got %#v", mapped.Value)
	}
	unmapped := p.TransformWrite(enumTag, "running")
	if unmapped != float64(1) {
		t.Fatalf("expected reverse ValueMap 1, got %#v (%T)", unmapped, unmapped)
	}
}

func TestPipelineReportOnChangeDeadbandAndHeartbeat(t *testing.T) {
	p := NewPipeline()
	tag := Tag{
		ID:                  "pressure",
		Name:                "pressure",
		Type:                TypeFloat64,
		Deadband:            0.5,
		ReportOnChange:      true,
		MinReportIntervalMs: 1000,
	}
	t0 := time.Unix(1700000000, 0)

	// 1. First reading always reports
	_, r1 := p.TransformRead("g1", tag, TagValue{Value: 10.0, Quality: QualityGood, Time: t0})
	if !r1 {
		t.Fatal("first reading should report")
	}

	// 2. Within deadband & before heartbeat -> suppressed
	_, r2 := p.TransformRead("g1", tag, TagValue{Value: 10.3, Quality: QualityGood, Time: t0.Add(200 * time.Millisecond)})
	if r2 {
		t.Fatal("delta 0.3 <= deadband 0.5 should be suppressed")
	}

	// 3. Exceeds deadband -> reports
	_, r3 := p.TransformRead("g1", tag, TagValue{Value: 11.0, Quality: QualityGood, Time: t0.Add(400 * time.Millisecond)})
	if !r3 {
		t.Fatal("delta 1.0 > deadband 0.5 should report")
	}

	// 4. Within deadband, but MinReportIntervalMs elapsed -> heartbeat reports
	_, r4 := p.TransformRead("g1", tag, TagValue{Value: 11.1, Quality: QualityGood, Time: t0.Add(1500 * time.Millisecond)})
	if !r4 {
		t.Fatal("minReportIntervalMs elapsed should trigger heartbeat report")
	}

	// 5. Quality transition to bad -> reports
	_, r5 := p.TransformRead("g1", tag, TagValue{Quality: QualityBad, Error: "timeout", Time: t0.Add(1600 * time.Millisecond)})
	if !r5 {
		t.Fatal("quality transition to bad should report")
	}
	// Duplicate bad with same error -> suppressed
	_, r6 := p.TransformRead("g1", tag, TagValue{Quality: QualityBad, Error: "timeout", Time: t0.Add(1700 * time.Millisecond)})
	if r6 {
		t.Fatal("repeated identical bad quality should be suppressed")
	}
	// Recovery back to good -> reports
	_, r7 := p.TransformRead("g1", tag, TagValue{Value: 11.1, Quality: QualityGood, Time: t0.Add(1800 * time.Millisecond)})
	if !r7 {
		t.Fatal("recovery to good quality should report")
	}
}
