package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jhzhang09/jetlinks-edge/pkg/pluginsdk"
)

func TestWebhookDeliverySignatureAndHeaders(t *testing.T) {
	var gotBody []byte
	var gotSig, gotTS, gotAuth, gotMethod string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotSig = r.Header.Get("X-JetLinks-Signature")
		gotTS = r.Header.Get("X-JetLinks-Timestamp")
		gotAuth = r.Header.Get("Authorization")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	inst, err := newWebhookInstance(map[string]interface{}{
		"url":         srv.URL,
		"method":      "PUT",
		"secret":      "top-secret",
		"headersJson": `{"Authorization":"Bearer demo"}`,
	})
	if err != nil {
		t.Fatalf("newWebhookInstance: %v", err)
	}
	defer func() { _ = inst.Close() }()

	ts := time.UnixMilli(1700000000123).UTC()
	err = inst.Send(context.Background(), pluginsdk.NorthMessage{
		GroupID:   "g-1",
		ProductID: "p-1",
		DeviceID:  "d-1",
		Type:      "property-report",
		Timestamp: ts,
		Payload: map[string]interface{}{
			"properties": map[string]interface{}{"temp": 25.5},
			"changes":    map[string]interface{}{"temp": 25.5},
		},
		BindingConfig: map[string]interface{}{"eventName": "custom-report"},
	})
	if err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	if gotMethod != http.MethodPut || gotAuth != "Bearer demo" {
		t.Fatalf("unexpected method/auth: %s / %s", gotMethod, gotAuth)
	}
	mac := hmac.New(sha256.New, []byte("top-secret"))
	_, _ = mac.Write([]byte(gotTS + "."))
	_, _ = mac.Write(gotBody)
	expectedSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if gotSig != expectedSig {
		t.Fatalf("signature mismatch: got %s want %s", gotSig, expectedSig)
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal(gotBody, &decoded); err != nil {
		t.Fatalf("invalid json body: %v", err)
	}
	if decoded["event"] != "custom-report" || decoded["deviceId"] != "d-1" {
		t.Fatalf("unexpected body: %+v", decoded)
	}
	st := inst.State()
	if !st.Connected || st.Stats["published"] != 1 || st.Stats["publishFailed"] != 0 {
		t.Fatalf("unexpected state: %+v", st)
	}
}

func TestWebhookRetryAndURLOverride(t *testing.T) {
	var hits atomic.Int32
	overrideSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) < 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer overrideSrv.Close()

	inst, err := newWebhookInstance(map[string]interface{}{
		"url":        "http://127.0.0.1:1/unused",
		"retryCount": 2,
	})
	if err != nil {
		t.Fatalf("newWebhookInstance: %v", err)
	}
	defer func() { _ = inst.Close() }()

	err = inst.Send(context.Background(), pluginsdk.NorthMessage{
		GroupID:       "g-2",
		BindingConfig: map[string]interface{}{"urlOverride": overrideSrv.URL},
		Payload:       map[string]interface{}{"properties": map[string]interface{}{"v": 1}},
	})
	if err != nil {
		t.Fatalf("expected retry recovery, got: %v", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 2 attempts, got %d", hits.Load())
	}
}

func TestWebhookNoRetryOn400(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	inst, err := newWebhookInstance(map[string]interface{}{
		"url":        srv.URL,
		"retryCount": 3,
	})
	if err != nil {
		t.Fatalf("newWebhookInstance: %v", err)
	}
	defer func() { _ = inst.Close() }()

	err = inst.Send(context.Background(), pluginsdk.NorthMessage{GroupID: "g-3"})
	if err == nil {
		t.Fatal("expected error for HTTP 400")
	}
	if hits.Load() != 1 {
		t.Fatalf("expected no retry on 400, got %d hits", hits.Load())
	}
	st := inst.State()
	if st.Connected || st.Stats["publishFailed"] != 1 {
		t.Fatalf("unexpected failure state: %+v", st)
	}
}
