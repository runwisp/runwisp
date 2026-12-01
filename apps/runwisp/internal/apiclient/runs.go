// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package apiclient

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
)

// RunsParams holds query parameters for listing runs.
type RunsParams struct {
	Limit         int
	Offset        int
	Status        string
	TaskName      string
	SortField     string
	SortDirection string
	StreakID      string
	CollapseSkips bool
}

func (c *Client) ListTasks(ctx context.Context) ([]model.TaskResponse, error) {
	var resp server.TasksResponseBody
	if err := c.doJSON(ctx, http.MethodGet, "/api/tasks", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Items, nil
}

func encodeRunsParams(params RunsParams) url.Values {
	q := url.Values{}
	if params.Limit > 0 {
		q.Set("limit", strconv.Itoa(params.Limit))
	}
	if params.Offset > 0 {
		q.Set("offset", strconv.Itoa(params.Offset))
	}
	if params.Status != "" {
		q.Set("status", params.Status)
	}
	if params.TaskName != "" {
		q.Set("taskName", params.TaskName)
	}
	if params.SortField != "" {
		q.Set("sortField", params.SortField)
	}
	if params.SortDirection != "" {
		q.Set("sortDirection", params.SortDirection)
	}
	if params.StreakID != "" {
		q.Set("streakId", params.StreakID)
	}
	if params.CollapseSkips {
		q.Set("collapseSkips", "true")
	}
	return q
}

func (c *Client) ListRuns(ctx context.Context, params RunsParams) ([]model.Run, int64, error) {
	path := "/api/runs"
	if qs := encodeRunsParams(params).Encode(); qs != "" {
		path += "?" + qs
	}

	var resp server.RunsResponseBody
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, 0, err
	}
	return resp.Items, resp.Total, nil
}

// TriggerRun starts a new run of a task, optionally supplying values for the
// task's declared parameters. Pass nil params for a bare trigger. A per-key nil
// pointer omits that parameter (overriding its default); an empty string passes
// an empty value.
//
// via declares this client's own provenance ("ui" for the TUI's Run Now, "cli"
// for the runwisp CLI) so the run history can tell them apart from a raw REST
// call; pass "" for none.
func (c *Client) TriggerRun(ctx context.Context, taskName string, params map[string]*string, via string) (*model.Run, error) {
	var body any
	if len(params) > 0 {
		body = map[string]any{"params": params}
	}
	path := fmt.Sprintf("/api/tasks/%s/run", taskName)
	if via != "" {
		path += "?via=" + url.QueryEscape(via)
	}
	return doJSONAs[model.Run](ctx, c, http.MethodPost, path, body)
}

// StartTask starts a service (un-parking it and filling empty instance
// slots) or triggers a task (no-op if a run is already active or queued).
// via is the same run-provenance label TriggerRun takes; pass "" for none.
func (c *Client) StartTask(ctx context.Context, taskName, via string) error {
	return c.postTaskAction(ctx, "start", taskName, via)
}

// RestartTask restarts every instance of a service, or stops a task's active
// run, waits for it to end, and triggers exactly one fresh run. via is the
// same run-provenance label TriggerRun takes; pass "" for none.
func (c *Client) RestartTask(ctx context.Context, taskName, via string) error {
	return c.postTaskAction(ctx, "restart", taskName, via)
}

// PauseTask stops a cron task's schedule from firing until ResumeTask; manual
// runs still work. Idempotent.
func (c *Client) PauseTask(ctx context.Context, taskName string) error {
	return c.postTaskAction(ctx, "pause", taskName, "")
}

// ResumeTask lets a paused cron schedule fire again. Idempotent.
func (c *Client) ResumeTask(ctx context.Context, taskName string) error {
	return c.postTaskAction(ctx, "resume", taskName, "")
}

// postTaskAction POSTs /api/tasks/{taskName}/{action}, tagging it with the
// optional via provenance label.
func (c *Client) postTaskAction(ctx context.Context, action, taskName, via string) error {
	path := fmt.Sprintf("/api/tasks/%s/%s", taskName, action)
	if via != "" {
		path += "?via=" + url.QueryEscape(via)
	}
	return c.doJSON(ctx, http.MethodPost, path, nil, nil)
}

// StopTask stops a service for the lifetime of the daemon, or cancels a
// task's active runs and drops anything queued.
func (c *Client) StopTask(ctx context.Context, taskName string) error {
	return c.postTaskAction(ctx, "stop", taskName, "")
}

// HookAction POSTs /api/hooks/tasks/{taskName}/{action}: start, stop or
// restart authenticated by one of the unit's hook tokens, seeded with SetToken,
// instead of a session.
func (c *Client) HookAction(ctx context.Context, action model.HookAction, taskName string) error {
	return c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/hooks/tasks/%s/%s", taskName, action), nil, nil)
}

// StopRun sends a stop signal to a running execution.
func (c *Client) StopRun(ctx context.Context, runID string) error {
	return c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/runs/%s/stop", runID), nil, nil)
}

// GetRun fetches a run by its (globally unique) ULID — the endpoint is
// task-scope-free.
func (c *Client) GetRun(ctx context.Context, runID string) (*model.Run, error) {
	return doJSONAs[model.Run](ctx, c, http.MethodGet, "/api/runs/"+runID, nil)
}

func (c *Client) DeleteRun(ctx context.Context, runID string) error {
	return c.doJSON(ctx, http.MethodDelete, fmt.Sprintf("/api/runs/%s", runID), nil, nil)
}

// BulkDeleteRuns soft-deletes every run matched by sel and returns how many rows
// were affected. The deletion is reversible with BulkRestoreRuns.
func (c *Client) BulkDeleteRuns(ctx context.Context, sel model.RunSelector) (int, error) {
	return c.bulkAffected(ctx, "/api/runs/bulk/delete", sel)
}

// BulkRestoreRuns clears the soft-delete marker on every run matched by sel —
// the inverse of BulkDeleteRuns. Returns how many rows were affected.
func (c *Client) BulkRestoreRuns(ctx context.Context, sel model.RunSelector) (int, error) {
	return c.bulkAffected(ctx, "/api/runs/bulk/restore", sel)
}

// BulkCancelRuns signals a stop to every running execution matched by sel and
// returns how many were signalled.
func (c *Client) BulkCancelRuns(ctx context.Context, sel model.RunSelector) (int, error) {
	return c.bulkAffected(ctx, "/api/runs/bulk/stop", sel)
}

// bulkAffected posts a selector to a bulk endpoint that reports an affected count.
func (c *Client) bulkAffected(ctx context.Context, path string, sel model.RunSelector) (int, error) {
	var resp server.BulkAffectedBody
	if err := c.doJSON(ctx, http.MethodPost, path, sel, &resp); err != nil {
		return 0, err
	}
	return resp.Affected, nil
}

// BulkRerunRuns triggers a fresh run for each run matched by sel and returns
// references to the runs it spawned.
func (c *Client) BulkRerunRuns(ctx context.Context, sel model.RunSelector) ([]server.TriggeredRunRef, error) {
	var resp server.BulkRerunBody
	if err := c.doJSON(ctx, http.MethodPost, "/api/runs/bulk/rerun", sel, &resp); err != nil {
		return nil, err
	}
	return resp.Triggered, nil
}

// BusyTasks names the tasks with a pending or running run, sorted. Services
// don't count: they are always running and restart with the daemon either way.
func (c *Client) BusyTasks(ctx context.Context) ([]string, error) {
	tasks, err := c.ListTasks(ctx)
	if err != nil {
		return nil, err
	}
	runs, _, err := c.ListRuns(ctx, RunsParams{Status: "pending,running", Limit: 500})
	if err != nil {
		return nil, err
	}
	return busyTasks(tasks, runs), nil
}

func busyTasks(tasks []model.TaskResponse, runs []model.Run) []string {
	services := map[string]bool{}
	for _, t := range tasks {
		if t.Kind.IsService() {
			services[t.Name] = true
		}
	}
	var busy []string
	for _, r := range runs {
		if !services[r.TaskName] && !slices.Contains(busy, r.TaskName) {
			busy = append(busy, r.TaskName)
		}
	}
	slices.Sort(busy)
	return busy
}
