// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package worker

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/eshu-hq/eshu-extension-host/internal/registry"
)

func TestSingleCallCursorFieldPassesThroughVerbatim(t *testing.T) {
	rawResult := `{"protocol_version":"collector-sdk/v1alpha1","state":"complete","facts":[{"kind":"repo"}],"cursor":{"cursor_value":"cur-99","etag":"W/\"abc\"","metadata":{"page":"1"}}}`
	runner := &fakeRunner{run: func(context.Context, []byte) ([]byte, error) {
		return []byte(rawResult), nil
	}}
	plane := &fakePlane{}
	serveOne(context.Background(), testConfig(), runner, plane, testLease())

	plane.mu.Lock()
	defer plane.mu.Unlock()
	var committed []byte
	for _, call := range plane.calls {
		if call.op == "CommitClaimFacts" {
			committed = call.result
		}
	}
	if string(committed) != rawResult {
		t.Fatalf("committed result = %s, want exact cursor passthrough %s", committed, rawResult)
	}
}

func TestPagedFinalPageCursorPassesThroughVerbatim(t *testing.T) {
	cfg := testConfig()
	cfg.SDKProtocol = registry.SDKProtocolV1Alpha3
	callIdx := 0
	runner := &fakeRunner{run: func(context.Context, []byte) ([]byte, error) {
		callIdx++
		if callIdx == 1 {
			return []byte(`{"protocol_version":"collector-sdk/v1alpha3","state":"partial","facts":[{"kind":"f1"}],"statuses":[],"page":{"page_index":0,"total_facts":2,"more":true,"cursor":"tok-1"}}`), nil
		}
		return []byte(`{"protocol_version":"collector-sdk/v1alpha3","state":"complete","facts":[{"kind":"f2"}],"statuses":[],"page":{"page_index":1,"total_facts":2,"more":false},"cursor":{"cursor_value":"opaque-cursor-2","watermark_at":"2026-11-06T12:00:00Z"}}`), nil
	}}
	plane := &fakePlane{}
	serveOne(context.Background(), cfg, runner, plane, testLease())

	plane.mu.Lock()
	defer plane.mu.Unlock()
	var committed []byte
	for _, call := range plane.calls {
		if call.op == "CommitClaimFacts" {
			committed = call.result
		}
	}
	if len(committed) == 0 {
		t.Fatalf("no CommitClaimFacts recorded; ops=%v", plane.ops())
	}
	var decoded struct {
		Facts  []json.RawMessage `json:"facts"`
		Page   json.RawMessage   `json:"page"`
		Cursor struct {
			CursorValue string `json:"cursor_value"`
			WatermarkAt string `json:"watermark_at"`
		} `json:"cursor"`
	}
	if err := json.Unmarshal(committed, &decoded); err != nil {
		t.Fatalf("decode committed: %v", err)
	}
	if len(decoded.Facts) != 2 || len(decoded.Page) != 0 {
		t.Fatalf("assembled facts=%d page=%s, want 2 facts and no page", len(decoded.Facts), decoded.Page)
	}
	if decoded.Cursor.CursorValue != "opaque-cursor-2" || decoded.Cursor.WatermarkAt != "2026-11-06T12:00:00Z" {
		t.Fatalf("cursor = %+v, want final page cursor preserved verbatim", decoded.Cursor)
	}
}

func TestPagedIntermediatePageCursorFailsTerminal(t *testing.T) {
	cfg := testConfig()
	cfg.SDKProtocol = registry.SDKProtocolV1Alpha3
	runner := &fakeRunner{run: func(context.Context, []byte) ([]byte, error) {
		return []byte(`{"protocol_version":"collector-sdk/v1alpha3","state":"partial","facts":[{"kind":"f1"}],"statuses":[],"page":{"page_index":0,"total_facts":2,"more":true,"cursor":"tok-1"},"cursor":{"cursor_value":"early"}}`), nil
	}}
	plane := &fakePlane{}
	serveOne(context.Background(), cfg, runner, plane, testLease())
	fails := plane.failCalls("FailTerminal")
	if len(fails) != 1 || fails[0].detail.Class != "invalid_result" {
		t.Fatalf("FailTerminal = %+v, want invalid_result for intermediate cursor", fails)
	}
}
