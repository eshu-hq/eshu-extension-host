// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Read plane: GetRunStatus, ListRuns, and ListCollectorInstances call the
// workflow.v1 POST read routes with Workflow-Protocol-Version: 1, bounded
// response bodies, and fail-closed decoding. HTTP 404 or protocol code
// not_found wraps cutovercontract.ErrRunNotFound alongside *CallError.
package claimplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
	"github.com/eshu-hq/eshu-sdk/workflowv1"
)

// compile check: Client satisfies the optional RunStatusReader seam.
var _ cutovercontract.RunStatusReader = (*Client)(nil)

// GetRunStatus reads one workflow run's status and requested_scope_set from
// POST /workflow.v1/GetRunStatus. A missing run (HTTP 404 or code not_found)
// returns an error wrapping both *CallError and cutovercontract.ErrRunNotFound.
func (c *Client) GetRunStatus(ctx context.Context, runID string) (cutovercontract.RunStatus, error) {
	const op = "GetRunStatus"
	if err := ctx.Err(); err != nil {
		return cutovercontract.RunStatus{}, fmt.Errorf("claimplane %s: %w", op, err)
	}
	trimmed := strings.TrimSpace(runID)
	if trimmed == "" {
		return cutovercontract.RunStatus{}, errors.New("claimplane GetRunStatus: run id is required")
	}
	status, envelope, body, err := c.roundTrip(ctx, op, pathGetRunStatus, workflowv1.GetRunStatusRequest{RunID: trimmed})
	if err != nil {
		return cutovercontract.RunStatus{}, err
	}
	if status < 200 || status > 299 {
		return cutovercontract.RunStatus{}, c.readCallError(op, status, envelope)
	}
	var resp workflowv1.GetRunStatusResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return cutovercontract.RunStatus{}, c.callErrorText(op, CodeInvalid, err.Error())
	}
	if strings.TrimSpace(resp.Run.RunID) == "" {
		return cutovercontract.RunStatus{}, c.callErrorText(op, CodeInvalid, "run status response missing run_id")
	}
	collectorKind := strings.TrimSpace(resp.Run.RequestedCollector)
	if collectorKind == "" && len(resp.Progress) > 0 {
		collectorKind = strings.TrimSpace(string(resp.Progress[0].CollectorKind))
	}
	return cutovercontract.RunStatus{
		RunID:               resp.Run.RunID,
		TriggerKind:         string(resp.Run.TriggerKind),
		State:               string(resp.Run.Status),
		RequestedScopeSet:   resp.Run.RequestedScopeSet,
		RequestedCollector:  resp.Run.RequestedCollector,
		CollectorKind:       collectorKind,
		CollectorInstanceID: scopeSetCollectorInstanceID(resp.Run.RequestedScopeSet),
		CreatedAt:           resp.Run.CreatedAt,
		UpdatedAt:           resp.Run.UpdatedAt,
		FinishedAt:          resp.Run.FinishedAt,
		AsOf:                resp.AsOf,
	}, nil
}

// ListRuns pages workflow run summaries from POST /workflow.v1/ListRuns.
func (c *Client) ListRuns(ctx context.Context, req cutovercontract.ListRunsRequest) (cutovercontract.ListRunsPage, error) {
	const op = "ListRuns"
	if err := ctx.Err(); err != nil {
		return cutovercontract.ListRunsPage{}, fmt.Errorf("claimplane %s: %w", op, err)
	}
	if req.Limit < 0 || req.Limit > 1000 {
		return cutovercontract.ListRunsPage{}, errors.New("claimplane ListRuns: limit must be between 0 and 1000")
	}
	wireReq := workflowv1.ListRunsRequest{
		Status: workflowv1.RunStatus(req.Status),
		Limit:  req.Limit,
		Cursor: req.Cursor,
	}
	status, envelope, body, err := c.roundTrip(ctx, op, pathListRuns, wireReq)
	if err != nil {
		return cutovercontract.ListRunsPage{}, err
	}
	if status < 200 || status > 299 {
		return cutovercontract.ListRunsPage{}, c.readCallError(op, status, envelope)
	}
	var resp workflowv1.ListRunsResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return cutovercontract.ListRunsPage{}, c.callErrorText(op, CodeInvalid, err.Error())
	}
	runs := make([]cutovercontract.RunSummary, 0, len(resp.Runs))
	for _, entry := range resp.Runs {
		if strings.TrimSpace(entry.RunID) == "" {
			return cutovercontract.ListRunsPage{}, c.callErrorText(op, CodeInvalid, "list runs response entry missing run_id")
		}
		runs = append(runs, cutovercontract.RunSummary{
			RunID:              entry.RunID,
			TriggerKind:        string(entry.TriggerKind),
			State:              string(entry.Status),
			RequestedScopeSet:  entry.RequestedScopeSet,
			RequestedCollector: entry.RequestedCollector,
			CreatedAt:          entry.CreatedAt,
			UpdatedAt:          entry.UpdatedAt,
			FinishedAt:         entry.FinishedAt,
		})
	}
	return cutovercontract.ListRunsPage{
		Runs:       runs,
		NextCursor: resp.NextCursor,
		AsOf:       resp.AsOf,
	}, nil
}

// ListCollectorInstances lists durable collector instances from
// POST /workflow.v1/ListCollectorInstances.
func (c *Client) ListCollectorInstances(ctx context.Context) ([]cutovercontract.CollectorInstance, error) {
	const op = "ListCollectorInstances"
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("claimplane %s: %w", op, err)
	}
	status, envelope, body, err := c.roundTrip(ctx, op, pathListCollectorInstances, struct{}{})
	if err != nil {
		return nil, err
	}
	if status < 200 || status > 299 {
		return nil, c.readCallError(op, status, envelope)
	}
	var resp workflowv1.ListCollectorInstancesResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, c.callErrorText(op, CodeInvalid, err.Error())
	}
	instances := make([]cutovercontract.CollectorInstance, 0, len(resp.Instances))
	for _, entry := range resp.Instances {
		if strings.TrimSpace(entry.InstanceID) == "" {
			return nil, c.callErrorText(op, CodeInvalid, "list collector instances response entry missing instance_id")
		}
		instances = append(instances, cutovercontract.CollectorInstance{
			InstanceID:     entry.InstanceID,
			CollectorKind:  string(entry.CollectorKind),
			Mode:           string(entry.Mode),
			Enabled:        entry.Enabled,
			Bootstrap:      entry.Bootstrap,
			ClaimsEnabled:  entry.ClaimsEnabled,
			DisplayName:    entry.DisplayName,
			Configuration:  entry.Configuration,
			LastObservedAt: entry.LastObservedAt,
			DeactivatedAt:  entry.DeactivatedAt,
			CreatedAt:      entry.CreatedAt,
			UpdatedAt:      entry.UpdatedAt,
		})
	}
	return instances, nil
}

// readCallError renders a non-2xx read-plane response, wrapping
// cutovercontract.ErrRunNotFound when the plane responds with HTTP 404 or
// protocol code not_found.
func (c *Client) readCallError(op string, status int, envelope workflowv1.ErrorEnvelope) error {
	if status == http.StatusNotFound || strings.TrimSpace(envelope.Code) == CodeNotFound {
		if strings.TrimSpace(envelope.Code) == "" {
			envelope.Code = CodeNotFound
		}
		callErr := c.callError(op, status, envelope)
		return fmt.Errorf("claimplane %s: %w: %w", op, callErr, cutovercontract.ErrRunNotFound)
	}
	return c.callError(op, status, envelope)
}

// scopeSetCollectorInstanceID extracts an optional collector_instance_id
// from a JSON-encoded requested_scope_set object. Plain-string or non-object
// scope sets return "".
func scopeSetCollectorInstanceID(requestedScopeSet string) string {
	trimmed := strings.TrimSpace(requestedScopeSet)
	if !strings.HasPrefix(trimmed, "{") {
		return ""
	}
	var doc struct {
		CollectorInstanceID string `json:"collector_instance_id"`
	}
	if err := json.Unmarshal([]byte(trimmed), &doc); err != nil {
		return ""
	}
	return strings.TrimSpace(doc.CollectorInstanceID)
}
