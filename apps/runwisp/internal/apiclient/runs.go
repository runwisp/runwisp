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
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
	"github.com/runwisp/runwisp/apps/runwisp/internal/server"
)

type RunsParams struct {
	Limit         int
	Offset        int
	Status        string
	TaskName      string
	SortField     string
	SortDirection string
	StreakID      string
	CollapseSkips bool
	TriggeredBy   string
	ActiveSince   time.Time // still going, or ended at or after
	CreatedBefore time.Time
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
	if params.TriggeredBy != "" {
		q.Set("triggeredBy", params.TriggeredBy)
	}
	if !params.ActiveSince.IsZero() {
		q.Set("activeSince", params.ActiveSince.Format(time.RFC3339Nano))
	}
	if !params.CreatedBefore.IsZero() {
		q.Set("createdBefore", params.CreatedBefore.Format(time.RFC3339Nano))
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

// TriggerRun starts a run. In params a nil value omits that parameter, default
// included, and an empty string passes an empty value. via names the client in
// the run history ("ui" for the TUI, "cli"); "" for none.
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

// StartTask starts a service's stopped instances, or triggers a task unless a
// run is already active or queued. via is as for TriggerRun.
func (c *Client) StartTask(ctx context.Context, taskName, via string) error {
	return c.postTaskAction(ctx, "start", taskName, via)
}

// RestartTask restarts every instance of a service, or stops a task's active
// run, waits for it and triggers exactly one. via is as for TriggerRun.
func (c *Client) RestartTask(ctx context.Context, taskName, via string) error {
	return c.postTaskAction(ctx, "restart", taskName, via)
}

// PauseTask stops a cron schedule from firing until ResumeTask; manual runs
// still work. Idempotent.
func (c *Client) PauseTask(ctx context.Context, taskName string) error {
	return c.postTaskAction(ctx, "pause", taskName, "")
}

func (c *Client) ResumeTask(ctx context.Context, taskName string) error {
	return c.postTaskAction(ctx, "resume", taskName, "")
}

func (c *Client) postTaskAction(ctx context.Context, action, taskName, via string) error {
	path := fmt.Sprintf("/api/tasks/%s/%s", taskName, action)
	if via != "" {
		path += "?via=" + url.QueryEscape(via)
	}
	return c.doJSON(ctx, http.MethodPost, path, nil, nil)
}

// StopTask stops a service for the lifetime of the daemon, or cancels a task's
// active runs and drops anything queued.
func (c *Client) StopTask(ctx context.Context, taskName string) error {
	return c.postTaskAction(ctx, "stop", taskName, "")
}

// HookAction starts, stops or restarts a unit with one of its hook tokens (set
// with SetToken) instead of a session.
func (c *Client) HookAction(ctx context.Context, action model.HookAction, taskName string) error {
	return c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/hooks/tasks/%s/%s", taskName, action), nil, nil)
}

func (c *Client) StopRun(ctx context.Context, runID string) error {
	return c.doJSON(ctx, http.MethodPost, fmt.Sprintf("/api/runs/%s/stop", runID), nil, nil)
}

func (c *Client) GetRun(ctx context.Context, runID string) (*model.Run, error) {
	return doJSONAs[model.Run](ctx, c, http.MethodGet, "/api/runs/"+runID, nil)
}

func (c *Client) DeleteRun(ctx context.Context, runID string) error {
	return c.doJSON(ctx, http.MethodDelete, fmt.Sprintf("/api/runs/%s", runID), nil, nil)
}

// BulkDeleteRuns soft-deletes the matched runs and returns how many;
// BulkRestoreRuns undoes it.
func (c *Client) BulkDeleteRuns(ctx context.Context, sel model.RunSelector) (int, error) {
	return c.bulkAffected(ctx, "/api/runs/bulk/delete", sel)
}

func (c *Client) BulkRestoreRuns(ctx context.Context, sel model.RunSelector) (int, error) {
	return c.bulkAffected(ctx, "/api/runs/bulk/restore", sel)
}

func (c *Client) BulkCancelRuns(ctx context.Context, sel model.RunSelector) (int, error) {
	return c.bulkAffected(ctx, "/api/runs/bulk/stop", sel)
}

func (c *Client) bulkAffected(ctx context.Context, path string, sel model.RunSelector) (int, error) {
	var resp server.BulkAffectedBody
	if err := c.doJSON(ctx, http.MethodPost, path, sel, &resp); err != nil {
		return 0, err
	}
	return resp.Affected, nil
}

func (c *Client) BulkRerunRuns(ctx context.Context, sel model.RunSelector) ([]server.TriggeredRunRef, error) {
	var resp server.BulkRerunBody
	if err := c.doJSON(ctx, http.MethodPost, "/api/runs/bulk/rerun", sel, &resp); err != nil {
		return nil, err
	}
	return resp.Triggered, nil
}

// BusyTasks names the tasks with a pending or running run, sorted. Services
// don't count: they always run and restart with the daemon either way.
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
