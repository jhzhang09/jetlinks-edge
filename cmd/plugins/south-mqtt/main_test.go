package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhzhang09/jetlinks-edge/pkg/pluginsdk"
)

type mockDriverHost struct {
	mu     sync.Mutex
	pushed []pluginsdk.TagValue
	group  string
}

func (h *mockDriverHost) PushValues(_ context.Context, groupID string, values []pluginsdk.TagValue) error {
	h.mu.Lock()
	h.group = groupID
	h.pushed = append(h.pushed, values...)
	h.mu.Unlock()
	return nil
}

func (h *mockDriverHost) Logf(string, ...interface{}) {}

func TestMQTTTopicMatches(t *testing.T) {
	cases := []struct {
		filter string
		topic  string
		want   bool
	}{
		{"a/b/c", "a/b/c", true},
		{"a/+/c", "a/x/c", true},
		{"a/+/c", "a/x/d", false},
		{"a/#", "a/b/c/d", true},
		{"a/b/#", "a/b", true},
		{"a/b/#", "a/c", false},
		{"#", "any/topic", true},
		{"", "a", false},
	}
	for _, tc := range cases {
		if got := mqttTopicMatches(tc.filter, tc.topic); got != tc.want {
			t.Fatalf("mqttTopicMatches(%q, %q) = %v, want %v", tc.filter, tc.topic, got, tc.want)
		}
	}
}

func TestMQTTSubCachePushStalenessAndValidation(t *testing.T) {
	host := &mockDriverHost{}
	inst, err := newMQTTSubInstance(map[string]interface{}{
		"broker":        "tcp://127.0.0.1:1883",
		"staleAfterSec": 10,
	}, host)
	if err != nil {
		t.Fatal(err)
	}

	tags := []pluginsdk.Tag{
		{
			ID:     "t-temp",
			Name:   "temp",
			Type:   "float64",
			Access: pluginsdk.AccessRO,
			Config: map[string]interface{}{
				"topic":    "plant/+/telemetry",
				"jsonPath": "$.metrics.temp",
			},
		},
		{
			ID:     "t-raw",
			Name:   "counter",
			Type:   "int32",
			Access: pluginsdk.AccessRW,
			Config: map[string]interface{}{
				"topic":         "plant/line1/count",
				"writeTopic":    "plant/line1/cmd",
				"writeTemplate": `{"id":"{{tagId}}","val":{{value}}}`,
			},
		},
	}

	if err := inst.ValidateTag(tags[0]); err != nil {
		t.Fatalf("ValidateTag valid failed: %v", err)
	}
	if err := inst.ValidateTag(pluginsdk.Tag{Name: "empty"}); err == nil {
		t.Fatal("expected ValidateTag to reject empty topic")
	}
	if err := inst.ValidateTag(pluginsdk.Tag{Name: "badpath", Address: "a/b", Config: map[string]interface{}{"jsonPath": "a..b"}}); err == nil {
		t.Fatal("expected ValidateTag to reject invalid jsonPath")
	}

	if err := inst.SyncGroup(context.Background(), pluginsdk.Group{ID: "g1", Mode: "subscribe"}, tags); err != nil {
		t.Fatal(err)
	}

	// Simulate incoming JSON message matching wildcard filter.
	now := time.Now()
	inst.handleIncomingMessage("plant/line1/telemetry", []byte(`{"metrics":{"temp":29.4}}`), now)
	inst.handleIncomingMessage("plant/line1/count", []byte(`42`), now)

	host.mu.Lock()
	if host.group != "g1" || len(host.pushed) != 2 {
		t.Fatalf("expected 2 pushed values for g1, got group=%q pushed=%+v", host.group, host.pushed)
	}
	host.mu.Unlock()

	vals, err := inst.ReadTags(context.Background(), tags)
	if err != nil {
		t.Fatal(err)
	}
	if vals[0].Quality != pluginsdk.QualityGood || vals[0].Value != 29.4 {
		t.Fatalf("unexpected temp value: %+v", vals[0])
	}
	if vals[1].Quality != pluginsdk.QualityGood || vals[1].Value != int64(42) {
		t.Fatalf("unexpected counter value: %+v", vals[1])
	}

	// Verify staleness expiration.
	inst.mu.Lock()
	entry := inst.cache["t-temp"]
	entry.at = time.Now().Add(-30 * time.Second)
	inst.cache["t-temp"] = entry
	inst.mu.Unlock()

	staleVals, _ := inst.ReadTags(context.Background(), tags[:1])
	if staleVals[0].Quality != pluginsdk.QualityBad || !strings.Contains(staleVals[0].Error, "expired") {
		t.Fatalf("expected expired bad quality, got %+v", staleVals[0])
	}

	// Verify write template & read-only rejection.
	if err := inst.WriteTag(context.Background(), tags[0], 1); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("expected read-only rejection, got %v", err)
	}
	rendered, err := renderWriteTemplate(tags[1].Config["writeTemplate"].(string), tags[1], 77)
	if err != nil || rendered != `{"id":"t-raw","val":77}` {
		t.Fatalf("unexpected rendered template: %q err=%v", rendered, err)
	}
}
