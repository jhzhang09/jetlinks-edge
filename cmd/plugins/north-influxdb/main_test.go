package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jhzhang09/jetlinks-edge/pkg/pluginsdk"
)

func TestInfluxLineFormattingAndSend(t *testing.T) {
	var gotQuery, gotAuth, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		gotAuth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	inst, err := newInfluxInstance(map[string]interface{}{
		"writeUrl":      srv.URL + "/api/v2/write",
		"org":           "edge",
		"bucket":        "plant",
		"token":         "secret-tok",
		"precision":     "ms",
		"measurement":   "line data",
		"extraTagsJson": `{"site":"plant a"}`,
	})
	if err != nil {
		t.Fatalf("newInfluxInstance: %v", err)
	}
	defer func() { _ = inst.Close() }()

	ts := time.UnixMilli(1700000000123)
	msg := pluginsdk.NorthMessage{
		GroupID:   "g1",
		ProductID: "p1",
		DeviceID:  "d1",
		Type:      "property-report",
		Timestamp: ts,
		Payload: map[string]interface{}{
			"properties": map[string]interface{}{
				"temp":   25.5,
				"status": `ok "good"`,
				"count":  int64(7),
				"online": true,
			},
		},
		BindingConfig: map[string]interface{}{
			"measurementOverride": "boiler,1",
			"extraTagsJson":       `{"zone":"north"}`,
		},
	}
	if err := inst.Send(context.Background(), msg); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !strings.Contains(gotQuery, "org=edge") || !strings.Contains(gotQuery, "bucket=plant") || !strings.Contains(gotQuery, "precision=ms") {
		t.Fatalf("unexpected query: %q", gotQuery)
	}
	if gotAuth != "Token secret-tok" {
		t.Fatalf("unexpected auth: %q", gotAuth)
	}
	want := `boiler\,1,device_id=d1,group_id=g1,product_id=p1,site=plant\ a,zone=north count=7i,online=true,status="ok \"good\"",temp=25.5 1700000000123`
	if gotBody != want {
		t.Fatalf("line mismatch:\n got: %s\nwant: %s", gotBody, want)
	}

	// Verify event message adds event tag and reads payload.data
	evMsg := pluginsdk.NorthMessage{
		GroupID:   "g1",
		DeviceID:  "d1",
		Type:      "event",
		Timestamp: ts,
		Payload: map[string]interface{}{
			"event": "overtemp",
			"data":  map[string]interface{}{"temp": 95.2},
		},
	}
	if err := inst.Send(context.Background(), evMsg); err != nil {
		t.Fatalf("Send event: %v", err)
	}
	if !strings.Contains(gotBody, "event=overtemp") || !strings.Contains(gotBody, "temp=95.2") {
		t.Fatalf("unexpected event line: %q", gotBody)
	}
}

func TestInfluxRetryBehavior(t *testing.T) {
	var hits atomic.Int32
	srv400 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv400.Close()

	inst, err := newInfluxInstance(map[string]interface{}{"writeUrl": srv400.URL, "retryCount": 3})
	if err != nil {
		t.Fatal(err)
	}
	err = inst.Send(context.Background(), pluginsdk.NorthMessage{
		GroupID: "g1", Type: "property-report", Payload: map[string]interface{}{"properties": map[string]interface{}{"a": 1.0}},
	})
	if err == nil || hits.Load() != 1 {
		t.Fatalf("expected 1 attempt on HTTP 400, got hits=%d err=%v", hits.Load(), err)
	}

	var hits500 atomic.Int32
	srv500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits500.Add(1) < 2 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv500.Close()

	inst2, err := newInfluxInstance(map[string]interface{}{"writeUrl": srv500.URL, "retryCount": 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := inst2.Send(context.Background(), pluginsdk.NorthMessage{
		GroupID: "g1", Type: "property-report", Payload: map[string]interface{}{"properties": map[string]interface{}{"a": 1.0}},
	}); err != nil {
		t.Fatalf("expected retry success, got %v", err)
	}
	if hits500.Load() != 2 {
		t.Fatalf("expected 2 attempts on transient 500, got %d", hits500.Load())
	}
}
