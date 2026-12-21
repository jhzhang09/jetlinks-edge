package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jhzhang09/jetlinks-edge/pkg/pluginsdk"
)

func TestJSONPathParseAndEval(t *testing.T) {
	doc := map[string]interface{}{
		"data": map[string]interface{}{
			"sensors": []interface{}{
				map[string]interface{}{"temp": 24.5, "ok": true},
				map[string]interface{}{"temp": 31.2, "ok": false},
			},
		},
	}
	cases := []struct {
		path string
		want interface{}
	}{
		{"data.sensors[0].temp", 24.5},
		{"$.data.sensors[1].temp", 31.2},
		{"data.sensors[0].ok", true},
	}
	for _, tc := range cases {
		segs, err := parseJSONPath(tc.path)
		if err != nil {
			t.Fatalf("parseJSONPath(%q): %v", tc.path, err)
		}
		got, err := evalJSONPath(doc, segs)
		if err != nil || got != tc.want {
			t.Fatalf("evalJSONPath(%q) = (%v, %v), want %v", tc.path, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "$", "data..temp", "data[abc]", "data[0", "data."} {
		if _, err := parseJSONPath(bad); err == nil {
			t.Fatalf("expected error for invalid path %q", bad)
		}
	}
}

func TestHTTPPollerCoalescingAuthAndWrite(t *testing.T) {
	var getHits atomic.Int32
	var gotAuth string
	var gotWriteBody map[string]interface{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.Method == http.MethodGet && r.URL.Path == "/telemetry" {
			getHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"metrics":{"temp":26.8,"humidity":"55","active":true},"arr":[10,20]}`))
			return
		}
		if r.Method == http.MethodPut && r.URL.Path == "/control" {
			_ = json.NewDecoder(r.Body).Decode(&gotWriteBody)
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	inst, err := newHTTPPollerInstance(map[string]interface{}{
		"baseUrl":     srv.URL,
		"defaultPath": "/telemetry",
		"authType":    "bearer",
		"authToken":   "tok-123",
	})
	if err != nil {
		t.Fatalf("newHTTPPollerInstance: %v", err)
	}
	defer func() { _ = inst.Close() }()

	tags := []pluginsdk.Tag{
		{ID: "t1", Name: "temp", Type: "float64", Access: pluginsdk.AccessRO, Config: map[string]interface{}{"jsonPath": "$.metrics.temp"}},
		{ID: "t2", Name: "humidity", Type: "int32", Access: pluginsdk.AccessRO, Address: "metrics.humidity"},
		{ID: "t3", Name: "item1", Type: "int32", Access: pluginsdk.AccessRO, Config: map[string]interface{}{"jsonPath": "arr[1]"}},
		{ID: "t4", Name: "missing", Type: "float64", Access: pluginsdk.AccessRO, Config: map[string]interface{}{"jsonPath": "metrics.nope"}},
	}

	vals, err := inst.ReadTags(context.Background(), tags)
	if err != nil {
		t.Fatalf("ReadTags: %v", err)
	}
	if getHits.Load() != 1 {
		t.Fatalf("expected 1 coalesced HTTP GET request, got %d", getHits.Load())
	}
	if gotAuth != "Bearer tok-123" {
		t.Fatalf("expected Bearer auth header, got %q", gotAuth)
	}
	if vals[0].Quality != pluginsdk.QualityGood || vals[0].Value != 26.8 {
		t.Fatalf("unexpected t1: %+v", vals[0])
	}
	if vals[1].Quality != pluginsdk.QualityGood || vals[1].Value != int64(55) {
		t.Fatalf("unexpected t2: %+v", vals[1])
	}
	if vals[2].Quality != pluginsdk.QualityGood || vals[2].Value != int64(20) {
		t.Fatalf("unexpected t3: %+v", vals[2])
	}
	if vals[3].Quality != pluginsdk.QualityBad {
		t.Fatalf("expected bad quality for missing path, got %+v", vals[3])
	}

	if err := inst.ValidateTag(pluginsdk.Tag{Name: "bad", Config: map[string]interface{}{"jsonPath": "a..b"}}); err == nil {
		t.Fatal("expected ValidateTag to reject malformed jsonPath")
	}
	if err := inst.WriteTag(context.Background(), tags[0], 1); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("expected read-only rejection, got %v", err)
	}

	rwTag := pluginsdk.Tag{
		ID:     "t-set",
		Name:   "setpoint",
		Type:   "float64",
		Access: pluginsdk.AccessRW,
		Config: map[string]interface{}{
			"writeEndpoint": "/control",
			"writeMethod":   "PUT",
			"writeTemplate": `{"tag":"{{name}}","val":{{value}}}`,
		},
	}
	if err := inst.WriteTag(context.Background(), rwTag, 42.5); err != nil {
		t.Fatalf("WriteTag: %v", err)
	}
	if gotWriteBody["tag"] != "setpoint" || gotWriteBody["val"] != 42.5 {
		t.Fatalf("unexpected write body: %+v", gotWriteBody)
	}
}
