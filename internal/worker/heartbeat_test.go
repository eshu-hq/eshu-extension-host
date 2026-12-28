// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Heartbeat liveness across paged collection: the lease heartbeat
// stays up for every collectPages call, so a long page stream renews
// the held lease instead of letting it lapse mid-stream.
package worker

import (
	"context"
	"testing"
	"time"
)

// TestLoopHeartbeatsDuringLongRun proves the heartbeat renews the held
// lease while a single-call collector run blocks: a beat lands before
// the run releases, every beat carries the held lease, and the claim
// still completes after the run finishes.
func TestLoopHeartbeatsDuringLongRun(t *testing.T) {
	release := make(chan struct{})
	runner := &fakeRunner{run: func(ctx context.Context, _ []byte) ([]byte, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return completeResult(), nil
		}
	}}
	plane := &fakePlane{answers: []claimAnswer{{lease: testLease(), found: true}}}
	cfg := testConfig()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Loop(ctx, cfg, runner, plane) }()
	deadline := time.Now().Add(2 * time.Second)
	for plane.heartbeatCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no heartbeat observed during a blocked run")
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	completeBy := time.Now().Add(2 * time.Second)
	for {
		completed := false
		for _, op := range plane.ops() {
			if op == "Complete" {
				completed = true
			}
		}
		if completed {
			break
		}
		if time.Now().After(completeBy) {
			t.Fatal("Complete never landed after the blocked run finished")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Loop: %v", err)
	}
	lease := testLease()
	for _, c := range plane.calls {
		if c.op == "Heartbeat" && c.lease != lease {
			t.Errorf("heartbeat lease = %+v, want %+v", c.lease, lease)
		}
	}
}

// TestLoopHeartbeatsDuringPagedContinuation proves the lease heartbeat
// stays up across every collectPages call: page 0 returns instantly, so
// any beat observed while page 1 is blocked must come from the
// continuation window — the release only opens after a beat lands,
// which closes the old done-too-early gap by construction.
func TestLoopHeartbeatsDuringPagedContinuation(t *testing.T) {
	cfg := pagedConfig("collector-sdk/v1alpha3")
	first := pageResult("collector-sdk/v1alpha3", "complete", []string{"a"},
		`{"cursor":"tok-1","more":true,"page_index":0,"total_facts":2}`)
	second := pageResult("collector-sdk/v1alpha3", "complete", []string{"b"},
		`{"more":false,"page_index":1,"total_facts":2}`)
	release := make(chan struct{})
	calls := 0
	runner := &fakeRunner{run: func(ctx context.Context, _ []byte) ([]byte, error) {
		calls++
		if calls == 1 {
			return first, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return second, nil
		}
	}}
	plane := &fakePlane{answers: []claimAnswer{{lease: testLease(), found: true}}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Loop(ctx, cfg, runner, plane) }()
	deadline := time.Now().Add(2 * time.Second)
	for plane.heartbeatCount() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no heartbeat observed while page 1 was in flight")
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	completeBy := time.Now().Add(2 * time.Second)
	for {
		completed := false
		for _, op := range plane.ops() {
			if op == "Complete" {
				completed = true
			}
		}
		if completed {
			break
		}
		if time.Now().After(completeBy) {
			t.Fatal("Complete never landed after the blocked page finished")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Loop: %v", err)
	}
}
