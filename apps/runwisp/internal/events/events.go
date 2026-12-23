// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package events

import (
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// EventType categorizes published messages.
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

// AllEventTypes lists the run/log lifecycle events SubscribeAll fans out to.
// EventSystemSample, EventConfigStale, EventTasksChanged and EventChatBlock are
// deliberately excluded: they are UI-push events, not lifecycle events, so notify (a SubscribeAll
// consumer) need not churn on them. Subscribers that want them attach directly
// with Subscribe(EventSystemSample, …).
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

// EventData is a sealed-union marker; the eventData() method exists only to constrain
// the type set. The single-method interface is intentional — it is not a behavioural abstraction.
type EventData interface { //NOSONAR: sealed-type discriminant, not a behavioural interface
	eventData()
}

// Event is the envelope delivered to subscribers.
type Event struct {
	Type      EventType `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Data      EventData `json:"data"`
}

// eventData seals the EventData type set.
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

// SystemSampleEvent carries a periodic system resource snapshot pushed to live
// dashboards so they don't poll /api/system. Uptime is formatted server-side
// from the daemon start time; the sample is the same shape the metrics history
// endpoint serves, so a viewer can append it straight onto the chart.
type SystemSampleEvent struct {
	Sample model.MetricsSample
	Uptime string
	Tasks  map[string]model.ResourceUsage // live usage per task; empty when nothing is measured
	Runs   map[string]model.ResourceUsage // live usage per running run, by run ID
	// OutputLines is how many lines each running run has printed so far, by run ID.
	OutputLines map[string]int64
}

// ConfigStaleEvent fires only when the daemon's config-staleness flips: a TOML
// edit lands un-applied (true) or a reload clears it (false). Dashboards drive
// the reload banner off this instead of polling /api/daemon.
type ConfigStaleEvent struct {
	Stale bool
}

// TasksChangedEvent fires when the live task list's state changes outside a
// run: a schedule pause/resume, a service stopped or started by an operator,
// or an applied reload. It carries nothing;
// dashboards refetch /api/tasks on it.
type TasksChangedEvent struct{}

// RunEvent tracks lifecycle updates for a run.
//
// LogPath is the on-disk log file resolved by the executor when the run
// starts. It is not persisted on the runs row — subscribers (station, notify)
// that need the path read it from the event envelope rather than the Run
// itself. Empty for events fired before the executor has resolved the path.
type RunEvent struct {
	Run     *model.Run `json:"run"`
	LogPath string     `json:"logPath,omitempty"`
	Error   string     `json:"error,omitempty"`
}

// RunDeletedEvent fires when a run row has been soft-deleted. The slim envelope
// is intentional: subscribers (notably the SSE-driven UI cache) only need the
// identity to splice the row out — they already have the full Run from prior
// events.
type RunDeletedEvent struct {
	RunID    string `json:"runId"`
	TaskName string `json:"taskName"`
}

// ServiceFatalEvent fires when a service instance exhausts its restart_attempts
// budget and the supervisor gives up restarting it. It carries enough context
// to alert loudly (notify maps it to a SevError in-app bell + global
// notifiers) without the subscriber needing to load the run row. Attempts is
// the consecutive fast-failure count that tripped FATAL; LastExitCode is the
// exit code of the final failed run.
type ServiceFatalEvent struct {
	TaskName      string `json:"taskName"`
	InstanceIndex int    `json:"instanceIndex"`
	Attempts      int    `json:"attempts"`
	LastExitCode  int    `json:"lastExitCode"`
}

// LogDiskPressureEvent fires once per run when min_free_space crosses the
// configured threshold during execution. KilledTask is true when the daemon
// also cancelled the run because its log_on_full was "kill". For other
// overflow policies the run keeps executing but its log writer is stopped.
type LogDiskPressureEvent struct {
	TaskName     string `json:"taskName"`
	RunID        string `json:"runId"`
	FreeBytes    int64  `json:"freeBytes"`
	MinFreeBytes int64  `json:"minFreeBytes"`
	KilledTask   bool   `json:"killedTask"`
}

// LogLineEvent carries one log line's worth of state. Each event represents
// exactly one line on disk; LineNum is the absolute, monotonically increasing
// line index assigned by LogWriter (= rotated_lines + line_count_in_segment),
// stable across rotations.
//
// Text is the user-facing content WITHOUT trailing newline and WITHOUT any
// disk-format prefix (e.g. "[ERR] " for stderr). Subscribers that need the
// on-disk byte representation rebuild it via logutil.FormatLine(Text, Stream).
//
// Continued marks segments 2..N of a logical line that the terminal renderer
// split when it exceeded MaxLineBufferSize characters. Each segment still gets
// its own LineNum.
//
// FrameCount is non-zero only on the anchor line of a settled progress bar or
// multi-line redraw: it reports how many prior whole-region frames were recorded
// for that line in the `.fhist` sidecar, so a viewer knows the line is clickable
// to rewind. Plain output carries 0.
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

// LogRegionEvent carries a snapshot of a still-animating output region (a `\r`
// progress bar or a multi-line ANSI redraw) for live viewers only. It is never
// persisted: the durable log receives the finalized frame as ordinary
// LogLineEvents when the region settles.
//
// Rows is the full current frame of the region in row order; subscribers
// REPLACE their overlay for (Stream, Epoch) wholesale on each event rather than
// merging — the next frame always supersedes the previous one, so a dropped
// snapshot self-heals. Epoch bumps whenever the region resets (clear screen,
// alt-screen, scroll-off), so a late snapshot from an old epoch can be
// discarded instead of painting over the current region.
//
// These events bypass line-number dedupe entirely (they carry no LineNum) and
// are droppable under SSE backpressure without counting as a gap.
type LogRegionEvent struct {
	TaskName    string   `json:"taskName"`
	RunID       string   `json:"runId"`
	ExecutionID string   `json:"executionId,omitempty"`
	Timestamp   int64    `json:"timestamp"`
	Stream      string   `json:"stream"`
	Epoch       int      `json:"epoch"`
	Rows        []string `json:"rows"`
}

// ChatBlockEvent carries a block of a live agent chat, whole: it replaces the
// block with the same ID, so a dropped one repairs itself with the next.
type ChatBlockEvent struct {
	RunID string          `json:"runId"`
	Block model.ChatBlock `json:"block"`
}

// EventHandler processes events.
type EventHandler func(event Event)

// Bus is a lightweight in-memory pub/sub hub.
//
// Publish invokes each handler synchronously on the caller's goroutine; handlers
// that need async fan-out (e.g. SSE streaming) must own their own buffered
// channel.
type Bus struct {
	subscribers map[EventType]map[int]EventHandler
	nextID      int
	mu          sync.RWMutex
}

// NewEventBus constructs a pub/sub bus.
func NewEventBus() *Bus {
	return &Bus{
		subscribers: make(map[EventType]map[int]EventHandler),
	}
}

// Subscribe registers a handler for a specific event type.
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

// SubscribeAll registers a handler for all event types listed in AllEventTypes.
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

// Publish broadcasts an event synchronously to all subscribers. Handlers are
// invoked on the caller's goroutine; panicking handlers are isolated via
// recover so one misbehaving subscriber cannot take down the caller.
//
// Callers that need async fan-out should push into their own buffered channel
// from the handler (the SSE streamer does this).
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

// Subscriber is the part of Bus a listener needs.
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

// SendDropOldest delivers v on ch, evicting the oldest buffered value when ch
// is full so the freshest signal always reaches the receiver. onEvict (may be
// nil) runs once per eviction. Every step is non-blocking; the loop retries
// only when a racing receiver drained ch between the send and the eviction.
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
