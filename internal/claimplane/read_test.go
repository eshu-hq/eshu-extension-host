// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package claimplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
)

func TestGetRunStatusHappyPathAndFields(t *testing.T) {
	var gotPath, gotVersion, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotVersion = r.Header.Get(protocolVersionHeader)
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"run": {
				"run_id": "run-42",
				"trigger_kind": "scheduled",
				"status": "running",
				"requested_scope_set": "{\"collector_instance_id\":\"scanner-1\",\"targets\":[]}",
				"requested_collector": "scanner_worker",
				"created_at": "2026-11-06T10:00:00Z",
				"updated_at": "2026-11-06T10:05:00Z"
			},
			"progress": [{"collector_kind": "scanner_worker", "total_work_items": 3}],
			"as_of": "2026-11-06T10:06:00Z",
			"extra_future_field": true
		}`)
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	got, err := c.GetRunStatus(context.Background(), "run-42")
	if err != nil {
		t.Fatalf("GetRunStatus error = %v", err)
	}
	if gotPath != "/workflow.v1/GetRunStatus" || gotVersion != "1" {
		t.Fatalf("request path/version = %q/%q, want /workflow.v1/GetRunStatus and 1", gotPath, gotVersion)
	}
	if gotBody != `{"run_id":"run-42"}` {
		t.Fatalf("request body = %q", gotBody)
	}
	if got.RunID != "run-42" || got.State != "running" || got.TriggerKind != "scheduled" {
		t.Fatalf("status = %+v", got)
	}
	if got.CollectorKind != "scanner_worker" || got.CollectorInstanceID != "scanner-1" {
		t.Fatalf("collector metadata = %q / %q", got.CollectorKind, got.CollectorInstanceID)
	}
	if !strings.Contains(got.RequestedScopeSet, `"scanner-1"`) {
		t.Fatalf("RequestedScopeSet = %q", got.RequestedScopeSet)
	}
	if !got.AsOf.Equal(time.Date(2026, 11, 6, 10, 6, 0, 0, time.UTC)) {
		t.Fatalf("AsOf = %v", got.AsOf)
	}
}

func TestGetRunStatusProgressCollectorKindFallbackAndPlainScopeSet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{
			"run": {
				"run_id": "run-9",
				"status": "completed",
				"requested_scope_set": "plain-scope-set"
			},
			"progress": [{"collector_kind": "vulnerability_intelligence"}]
		}`)
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	got, err := c.GetRunStatus(context.Background(), "run-9")
	if err != nil {
		t.Fatalf("GetRunStatus error = %v", err)
	}
	if got.CollectorKind != "vulnerability_intelligence" {
		t.Fatalf("CollectorKind = %q, want progress fallback", got.CollectorKind)
	}
	if got.CollectorInstanceID != "" {
		t.Fatalf("CollectorInstanceID = %q, want empty for non-JSON scope set", got.CollectorInstanceID)
	}
}

func TestGetRunStatusNotFoundMapsToErrRunNotFound(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"http 404 with code", http.StatusNotFound, `{"code":"not_found","message":"missing run"}`},
		{"http 404 bare body", http.StatusNotFound, `not found`},
		{"http 400 with not_found code", http.StatusBadRequest, `{"code":"not_found","message":"gone"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			c := newTestClient(t, srv.URL)
			_, err := c.GetRunStatus(context.Background(), "run-missing")
			if !errors.Is(err, cutovercontract.ErrRunNotFound) {
				t.Fatalf("err = %v, want ErrRunNotFound", err)
			}
			var callErr *CallError
			if !errors.As(err, &callErr) || !callErr.NotFound() {
				t.Fatalf("err = %v, want wrapped CallError.NotFound()", err)
			}
		})
	}
}

func TestGetRunStatusFailClosedErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := newTestClient(t, "http://127.0.0.1:1")
	if _, err := c.GetRunStatus(ctx, "run-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v, want context.Canceled", err)
	}
	if _, err := c.GetRunStatus(context.Background(), "   "); err == nil {
		t.Fatal("blank runID = nil error, want refusal")
	}

	// Transport failure.
	closed := httptest.NewServer(http.NewServeMux())
	closed.Close()
	cClosed := newTestClient(t, closed.URL)
	if _, err := cClosed.GetRunStatus(context.Background(), "run-1"); err == nil {
		t.Fatal("transport failure = nil error, want CallError")
	}

	// 500, malformed JSON, missing run_id, oversized body.
	for _, tc := range []struct {
		name   string
		status int
		body   string
		max    int64
	}{
		{"server 500", http.StatusInternalServerError, `{"code":"internal","message":"boom"}`, 0},
		{"malformed json", http.StatusOK, `{bad`, 0},
		{"missing run_id", http.StatusOK, `{"run":{"status":"running"}}`, 0},
		{"malformed scope set json", http.StatusOK, `{"run":{"run_id":"r1","status":"running","requested_scope_set":"{bad"}}`, 0},
		{"oversized", http.StatusOK, strings.Repeat("x", 2048), 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			cfg := testConfig(srv.URL)
			cfg.MaxResponseBytes = tc.max
			cli, err := NewClient(cfg)
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			got, err := cli.GetRunStatus(context.Background(), "r1")
			if tc.name == "malformed scope set json" {
				if err != nil || got.CollectorInstanceID != "" {
					t.Fatalf("got=%+v err=%v, want tolerated non-object scope set", got, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("%s: got nil error, want fail-closed", tc.name)
			}
		})
	}
}

func TestListRunsRoundTripAndErrors(t *testing.T) {
	var gotReq cutovercontract.ListRunsRequest
	var gotVersion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/workflow.v1/ListRuns" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotVersion = r.Header.Get(protocolVersionHeader)
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		_, _ = io.WriteString(w, `{
			"runs": [
				{"run_id":"r2","trigger_kind":"manual","status":"running","requested_collector":"github"},
				{"run_id":"r1","trigger_kind":"scheduled","status":"completed"}
			],
			"next_cursor": "cur-2",
			"as_of": "2026-11-06T12:00:00Z"
		}`)
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	page, err := c.ListRuns(context.Background(), cutovercontract.ListRunsRequest{Status: "running", Limit: 10, Cursor: "cur-1"})
	if err != nil {
		t.Fatalf("ListRuns error = %v", err)
	}
	if gotVersion != "1" || gotReq.Status != "running" || gotReq.Limit != 10 || gotReq.Cursor != "cur-1" {
		t.Fatalf("sent req = %+v version=%q", gotReq, gotVersion)
	}
	if len(page.Runs) != 2 || page.Runs[0].RunID != "r2" || page.Runs[0].State != "running" || page.NextCursor != "cur-2" {
		t.Fatalf("page = %+v", page)
	}

	// Out-of-range limits and canceled ctx fail closed locally.
	if _, err := c.ListRuns(context.Background(), cutovercontract.ListRunsRequest{Limit: -1}); err == nil {
		t.Fatal("negative limit = nil error, want refusal")
	}
	if _, err := c.ListRuns(context.Background(), cutovercontract.ListRunsRequest{Limit: 1001}); err == nil {
		t.Fatal("limit > 1000 = nil error, want refusal")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.ListRuns(ctx, cutovercontract.ListRunsRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v", err)
	}

	// Bad responses.
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"404", http.StatusNotFound, `{"code":"not_found","message":"none"}`},
		{"bad json", http.StatusOK, `{bad`},
		{"blank run_id", http.StatusOK, `{"runs":[{"status":"running"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer badSrv.Close()
			if _, err := newTestClient(t, badSrv.URL).ListRuns(context.Background(), cutovercontract.ListRunsRequest{}); err == nil {
				t.Fatalf("%s: got nil error", tc.name)
			}
		})
	}
}

func TestListCollectorInstancesRoundTripAndErrors(t *testing.T) {
	var gotPath, gotVersion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotVersion = r.Header.Get(protocolVersionHeader)
		_, _ = io.WriteString(w, `{
			"instances": [
				{
					"instance_id": "inst-1",
					"collector_kind": "github",
					"mode": "extension",
					"enabled": true,
					"claims_enabled": true,
					"display_name": "GitHub Collector"
				}
			],
			"as_of": "2026-11-06T12:00:00Z"
		}`)
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	instances, err := c.ListCollectorInstances(context.Background())
	if err != nil {
		t.Fatalf("ListCollectorInstances error = %v", err)
	}
	if gotPath != "/workflow.v1/ListCollectorInstances" || gotVersion != "1" {
		t.Fatalf("path/version = %q/%q", gotPath, gotVersion)
	}
	if len(instances) != 1 || instances[0].InstanceID != "inst-1" || !instances[0].ClaimsEnabled {
		t.Fatalf("instances = %+v", instances)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.ListCollectorInstances(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v", err)
	}

	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"503", http.StatusServiceUnavailable, `{"code":"unavailable","message":"down"}`},
		{"bad json", http.StatusOK, `not-json`},
		{"blank instance_id", http.StatusOK, `{"instances":[{"collector_kind":"github"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer badSrv.Close()
			if _, err := newTestClient(t, badSrv.URL).ListCollectorInstances(context.Background()); err == nil {
				t.Fatalf("%s: got nil error", tc.name)
			}
		})
	}
}

func TestClaimNextPopulatesRunIDOnLease(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"issued":true,"grant":{"work_item":{"work_item_id":"w1","run_id":"run-77","scope_id":"scope-1","source_run_id":"sr-1","generation_id":"gen-1","source_system":"src-1","attempt_count":1},"claim":{"claim_id":"c1","fencing_token":5}}}`)
	}))
	defer srv.Close()

	lease, found, err := newTestClient(t, srv.URL).ClaimNext(context.Background(), testClaimRequest())
	if err != nil || !found {
		t.Fatalf("ClaimNext = %v/%v, want found/nil", found, err)
	}
	if lease.RunID != "run-77" {
		t.Fatalf("lease.RunID = %q, want run-77", lease.RunID)
	}
}
