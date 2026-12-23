// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

// Package events is the daemon's in-memory event bus. It is best-effort: handlers
// run synchronously on the publisher's goroutine, so they must not block, and
// nothing is stored. State that must survive goes to storage.
package events

import (
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

type EventType string

const (
	EventRunCreated      EventType = "run.created"
	EventRunStarted      EventType = "run.started"
	EventRunCompleted    EventType = "run.completed"
	EventRunFailed       EventType = "run.failed"
	EventRunUpdated      EventType = "run.updated"
	EventRunDeleted      EventType = "run.deleted"
	EventRunLongRunning  EventType = "run.long_running"
	EventRunNeedsInput   EventType = "run.needs_input"
	EventLogLine         EventType = "log.line"
	EventLogRegion       EventType = "log.region"
	EventLogDiskPressure EventType = "log.disk_pressure"
	EventChatBlock       EventType = "chat.block"
	EventServiceFatal    EventType = "service.fatal"
	EventSystemSample    EventType = "system"
	EventConfigStale     EventType = "config.stale"
	EventTasksChanged    EventType = "tasks.changed"
)

// AllEventTypes are the lifecycle events SubscribeAll delivers. The UI-push ones
// (system sample, config stale, tasks changed, chat block) are left out so that
// notify doesn't churn on them; subscribe to those directly.
var AllEventTypes = []EventType{
	EventRunCreated,
	EventRunStarted,
	EventRunCompleted,
	EventRunFailed,
	EventRunUpdated,
	EventRunDeleted,
	EventRunLongRunning,
	EventRunNeedsInput,
	EventLogLine,
	EventLogRegion,
	EventLogDiskPressure,
	EventServiceFatal,
}

// EventData is a sealed union; eventData() only constrains the type set.
type EventData interface { //NOSONAR: sealed-type discriminant, not a behavioural interface
	eventData()
}

type Event struct {
	Type      EventType `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Data      EventData `json:"data"`
}

func (RunEvent) eventData()             {}
func (RunDeletedEvent) eventData()      {}
func (LogLineEvent) eventData()         {}
func (LogRegionEvent) eventData()       {}
func (LogDiskPressureEvent) eventData() {}
func (ServiceFatalEvent) eventData()    {}
func (SystemSampleEvent) eventData()    {}
func (ConfigStaleEvent) eventData()     {}
func (TasksChangedEvent) eventData()    {}
func (ChatBlockEvent) eventData()       {}

// SystemSampleEvent pushes the periodic resource snapshot to dashboards, in the
// shape of the metrics history so a viewer can append it to the chart.
type SystemSampleEvent struct {
	Sample model.MetricsSample
	Uptime string
	Tasks  map[string]model.ResourceUsage // live usage per task; empty when nothing is measured
	Runs   map[string]model.ResourceUsage // live usage per running run, by run ID
	// OutputLines is how many lines each running run has printed so far, by run ID.
	OutputLines map[string]int64
}

// ConfigStaleEvent fires only when staleness flips: a TOML edit is not applied
// yet (true) or a reload cleared it (false).
type ConfigStaleEvent struct {
	Stale bool
}

// TasksChangedEvent fires when the task list changes outside a run: a pause or
// resume, a service stopped or started, an applied reload. Dashboards refetch.
type TasksChangedEvent struct{}

// RunEvent tracks a run's lifecycle. LogPath is the run's log file, which the
// runs row doesn't hold; empty before the executor has resolved it.
type RunEvent struct {
	Run     *model.Run `json:"run"`
	LogPath string     `json:"logPath,omitempty"`
	Error   string     `json:"error,omitempty"`
}

// RunDeletedEvent fires when a run row is soft-deleted.
type RunDeletedEvent struct {
	RunID    string `json:"runId"`
	TaskName string `json:"taskName"`
}

// ServiceFatalEvent fires when an instance used up restart_attempts and the
// supervisor gave up. Attempts counts its fast failures in a row; LastExitCode
// is the last run's.
type ServiceFatalEvent struct {
	TaskName      string `json:"taskName"`
	InstanceIndex int    `json:"instanceIndex"`
	Attempts      int    `json:"attempts"`
	LastExitCode  int    `json:"lastExitCode"`
}

// LogDiskPressureEvent fires once per run when free space falls below
// min_free_space. KilledTask is true when log_on_full = "kill" cancelled the
// run; otherwise it goes on with its log stopped.
type LogDiskPressureEvent struct {
	TaskName     string `json:"taskName"`
	RunID        string `json:"runId"`
	FreeBytes    int64  `json:"freeBytes"`
	MinFreeBytes int64  `json:"minFreeBytes"`
	KilledTask   bool   `json:"killedTask"`
}

// LogLineEvent is one line on disk. LineNum is absolute and stable across
// rotations. Text has no trailing newline and no disk prefix such as "[ERR] ".
// Continued marks segments 2..N of a line split at MaxLineBufferSize, each with
// its own LineNum. FrameCount is how many earlier frames of a settled progress
// bar the sidecar holds, set on its anchor line only.
type LogLineEvent struct {
	TaskName    string `json:"taskName"`
	RunID       string `json:"runId"`
	ExecutionID string `json:"executionId,omitempty"`
	LineNum     int64  `json:"lineNum"`
	Timestamp   int64  `json:"timestamp"`
	Stream      string `json:"stream"`
	Text        string `json:"text"`
	Continued   bool   `json:"continued,omitempty"`
	FrameCount  int    `json:"frameCount,omitempty"`
}

// LogRegionEvent is the current frame of a still-animating region, for live
// viewers only; the log gets the final frame as LogLineEvents. Rows replaces
// the overlay for (Stream, Epoch) whole, so a dropped frame repairs itself and
// doesn't count as a gap. Epoch rises when the region resets, so a late frame
// of an old one can be discarded.
type LogRegionEvent struct {
	TaskName    string   `json:"taskName"`
	RunID       string   `json:"runId"`
	ExecutionID string   `json:"executionId,omitempty"`
	Timestamp   int64    `json:"timestamp"`
	Stream      string   `json:"stream"`
	Epoch       int      `json:"epoch"`
	Rows        []string `json:"rows"`
}

// ChatBlockEvent is a block of a live agent chat, whole: it replaces the block
// with the same ID, so a dropped one repairs itself with the next.
type ChatBlockEvent struct {
	RunID string          `json:"runId"`
	Block model.ChatBlock `json:"block"`
}

type EventHandler func(event Event)

// Bus is an in-memory pub/sub hub. Handlers run synchronously on the
// publisher's goroutine; one that needs async fan-out owns a buffered channel.
type Bus struct {
	subscribers map[EventType]map[int]EventHandler
	nextID      int
	mu          sync.RWMutex
}

func NewEventBus() *Bus {
	return &Bus{
		subscribers: make(map[EventType]map[int]EventHandler),
	}
}

func (eBus *Bus) Subscribe(eventType EventType, handler EventHandler) func() {
	eBus.mu.Lock()
	defer eBus.mu.Unlock()

	id := eBus.nextID
	eBus.nextID++

	if eBus.subscribers[eventType] == nil {
		eBus.subscribers[eventType] = make(map[int]EventHandler)
	}
	eBus.subscribers[eventType][id] = handler

	return func() {
		eBus.remove(eventType, id)
	}
}

func (eBus *Bus) SubscribeAll(handler EventHandler) func() {
	var unsubscribers []func()
	for _, eventType := range AllEventTypes {
		unsubscribers = append(unsubscribers, eBus.Subscribe(eventType, handler))
	}

	return func() {
		for _, unsubscribe := range unsubscribers {
			unsubscribe()
		}
	}
}

// Publish calls every handler on the caller's goroutine. A panicking handler is
// recovered, so it can't take down the caller.
func (eBus *Bus) Publish(eventType EventType, data EventData) {
	event := Event{
		Type:      eventType,
		Timestamp: time.Now(),
		Data:      data,
	}

	handlers := eBus.copyHandlers(eventType)
	for _, handler := range handlers {
		eBus.invoke(handler, event)
	}
}

func (eBus *Bus) invoke(handler EventHandler, event Event) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("EventBus: recovered from panic in handler", "panic", r)
		}
	}()
	handler(event)
}

func (eBus *Bus) copyHandlers(eventType EventType) []EventHandler {
	eBus.mu.RLock()
	defer eBus.mu.RUnlock()

	return slices.Collect(maps.Values(eBus.subscribers[eventType]))
}

func (eBus *Bus) remove(eventType EventType, id int) {
	eBus.mu.Lock()
	defer eBus.mu.Unlock()

	if subscribers, ok := eBus.subscribers[eventType]; ok {
		delete(subscribers, id)
		if len(subscribers) == 0 {
			delete(eBus.subscribers, eventType)
		}
	}
}

type Subscriber interface {
	Subscribe(eventType EventType, handler EventHandler) func()
}

// OnRunEnd calls fn when the run ends, until the returned func is called.
func OnRunEnd(bus Subscriber, runID string, fn func()) func() {
	onEnd := func(e Event) {
		if re, ok := e.Data.(RunEvent); ok && re.Run != nil && re.Run.ID == runID {
			fn()
		}
	}
	stopCompleted := bus.Subscribe(EventRunCompleted, onEnd)
	stopFailed := bus.Subscribe(EventRunFailed, onEnd)
	return func() {
		stopCompleted()
		stopFailed()
	}
}

// RunEnded is OnRunEnd as a channel that receives once the run ends.
func RunEnded(bus Subscriber, runID string) (<-chan struct{}, func()) {
	ended := make(chan struct{}, 1)
	return ended, OnRunEnd(bus, runID, func() { SendDropOldest(ended, struct{}{}, nil) })
}

// SendDropOldest delivers v without blocking, evicting the oldest buffered value
// when ch is full. onEvict (may be nil) runs once per eviction. The loop repeats
// only when a receiver drained ch between the send and the eviction.
func SendDropOldest[T any](ch chan T, v T, onEvict func()) {
	for {
		select {
		case ch <- v:
			return
		default:
		}
		select {
		case <-ch:
			if onEvict != nil {
				onEvict()
			}
		default:
		}
	}
}
