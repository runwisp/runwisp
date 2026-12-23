// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/sse"
	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
	"github.com/runwisp/runwisp/apps/runwisp/internal/events"
	"github.com/runwisp/runwisp/apps/runwisp/internal/logutil"
	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// errRepliesNeedAuth: anyone who can reach an auth-off daemon could otherwise
// steer an agent that runs commands here.
var errRepliesNeedAuth = errors.New("replies over the network are off while RUNWISP_AUTH=off; set RUNWISP_ALLOW=agent-replies to allow them")

// AgentChats are the chats whose agent is working right now.
type AgentChats interface {
	// LiveChat is the chat of a run so far; false when no agent works in it.
	LiveChat(runID string) ([]model.ChatBlock, bool)
	// AnswerChat is false when the agent no longer waits on that question.
	AnswerChat(ctx context.Context, runID, blockID string, answer model.ChatAnswer) bool
}

type noAgentChats struct{}

func (noAgentChats) LiveChat(string) ([]model.ChatBlock, bool) { return nil, false }
func (noAgentChats) AnswerChat(context.Context, string, string, model.ChatAnswer) bool {
	return false
}

type ChatTurn struct {
	Run    model.Run         `json:"run"`
	Blocks []model.ChatBlock `json:"blocks" doc:"What happened in this turn, oldest first"`
}

type ChatBody struct {
	Agent model.AgentKind `json:"agent,omitempty" enum:"claude,codex" doc:"The agent that answers a reply; absent when the task no longer has one"`
	Turns []ChatTurn      `json:"turns" doc:"Every run of the chat, oldest first"`
	// ReplyBlocked is computed here so both UIs use the same words.
	ReplyBlocked  string `json:"replyBlocked,omitempty" doc:"Why no reply is possible; absent when one is. While a turn is running, only a reason that also stops answering its question: the rest shows once it ends."`
	SignInCommand string `json:"signInCommand,omitempty" doc:"The command that signs the agent's CLI in, when the last turn failed because it isn't"`
}

type ChatOutput struct {
	Body ChatBody
}

func (srv *Server) humaGetChat(ctx context.Context, input *RunIDInput) (*ChatOutput, error) {
	runs, err := srv.runService.chatRuns(ctx, input.RunID)
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to load chat")
	}
	body := ChatBody{Turns: make([]ChatTurn, len(runs))}
	for i := range runs {
		body.Turns[i] = ChatTurn{Run: runs[i], Blocks: srv.chatBlocks(&runs[i])}
	}
	last := body.Turns[len(runs)-1]
	task, _ := srv.opts.Tasks.Get(last.Run.TaskName)
	if task != nil && task.Agent != nil {
		body.Agent = task.Agent.Kind
	}
	body.ReplyBlocked = srv.replyBlocked(ctx, task, last)
	if body.Agent != "" && chatErrorCode(last.Blocks) == model.ChatSignedOut {
		body.SignInCommand = signInCommand(task, IsLocalTrustedCtx(ctx), config.RunningInContainer(), os.Geteuid(), os.Hostname)
	}
	return &ChatOutput{Body: body}, nil
}

// chatBlocks reads from the executor while the agent works, else from disk. A turn
// cut short by a crash has blocks that never ended.
func (srv *Server) chatBlocks(run *model.Run) []model.ChatBlock {
	if blocks, live := srv.opts.AgentChats.LiveChat(run.ID); live {
		return blocks
	}
	blocks := logutil.ReadChat(logutil.ResolveRunLogPath(srv.opts.LogDir, run.TaskName, run.ID, run.CreatedAt))
	if blocks == nil {
		return []model.ChatBlock{}
	}
	if run.Status.IsTerminal() {
		for i := range blocks {
			if blocks[i].Status == model.ChatRunning {
				blocks[i].Status = model.ChatFailed
			}
		}
	}
	return blocks
}

// replyBlocked is why the chat can't go on, or "". While a turn is live, only what
// also stops an answer counts: the run keeps the definition it started with, so
// its question can be answered whatever the task says now.
func (srv *Server) replyBlocked(ctx context.Context, task *model.Task, last ChatTurn) string {
	switch {
	case !srv.repliesAllowed(ctx):
		return "Replies over the network are off while RUNWISP_AUTH=off."
	case !last.Run.Status.IsTerminal():
		return ""
	case task == nil || task.Agent == nil:
		return "This task no longer runs an agent."
	case task.CheckTrigger() == model.TriggerBlockedManualDisabled:
		return "manual_trigger is off for this task, so it can't be continued by hand."
	case chatErrorCode(last.Blocks) == model.ChatExpired:
		return "This chat has expired: the agent no longer has its session."
	case last.Run.AgentSession == nil:
		return "The agent never started, so there is no chat to continue."
	default:
		return ""
	}
}

func chatErrorCode(blocks []model.ChatBlock) model.ChatErrorCode {
	if len(blocks) == 0 {
		return ""
	}
	return blocks[len(blocks)-1].Code
}

// repliesAllowed: with sign-in off, only the local socket may steer an agent.
func (srv *Server) repliesAllowed(ctx context.Context) bool {
	return !srv.opts.NoAuth || srv.opts.AllowAgentReplies || IsLocalTrustedCtx(ctx)
}

// signInCommand is what to type, and where, to sign in the account the agent runs
// under. here is a caller on the local socket: already on this machine, or in this
// container, as the daemon's own account.
func signInCommand(task *model.Task, here, inContainer bool, euid int, hostname func() (string, error)) string {
	login := "claude auth login"
	if task.Agent.Kind == model.AgentCodex {
		login = "codex login"
	}
	user, _, _ := model.ParseRunUserSpec(task.RunUser)
	if inContainer && !here {
		if task.Agent.Kind == model.AgentCodex {
			login += " --device-auth" // the browser can't reach a port in here
		}
		name, err := hostname() // the container's ID, unless it was given a name
		if err != nil {
			name = "<container>"
		}
		if user != "" {
			name = "-u " + user + " " + name
		}
		return "docker exec -it " + name + " " + login
	}
	if user == "" && euid == 0 && !here {
		user = "root"
	}
	if user != "" {
		return "sudo -iu " + user + " " + login
	}
	return login
}

// ReplyInput's message is all a caller decides. Agent, model, folder, account and
// permissions come from the config.
type ReplyInput struct {
	RunIDInput
	Via  string `query:"via" enum:"ui,cli," doc:"Declares the caller for run provenance: 'ui' (Web UI / TUI). Omit for a plain API call."`
	Body struct {
		Message string `json:"message" minLength:"1" maxLength:"100000" doc:"What to tell the agent"`
	}
}

func (srv *Server) humaReply(ctx context.Context, input *ReplyInput) (*RunOutput, error) {
	if !srv.repliesAllowed(ctx) {
		return nil, huma.Error403Forbidden(errRepliesNeedAuth.Error())
	}
	if strings.TrimSpace(input.Body.Message) == "" {
		return nil, huma.Error422UnprocessableEntity("the message is empty")
	}
	runs, err := srv.runService.chatRuns(ctx, input.RunID)
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to load chat")
	}
	return srv.continueChat(ctx, runs, model.ChatReply{Message: input.Body.Message}, input.Via)
}

// continueChat starts the chat's next turn. What was allowed for the whole chat is
// read from its blocks, since the agent's process that knew is gone.
func (srv *Server) continueChat(ctx context.Context, runs []model.Run, reply model.ChatReply, via string) (*RunOutput, error) {
	for i := range runs {
		reply.Granted = append(reply.Granted, model.GrantedCalls(srv.chatBlocks(&runs[i]))...)
	}
	run, err := srv.runService.reply(&runs[len(runs)-1], reply, viaToTriggeredBy(via))
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to reply")
	}
	return &RunOutput{Body: *run}, nil
}

// AnswerInput says yes or no to a call the agent asked about.
type AnswerInput struct {
	RunIDInput
	Via  string `query:"via" enum:"ui,cli," doc:"Declares the caller for run provenance: 'ui' (Web UI / TUI). Omit for a plain API call."`
	Body struct {
		BlockID string           `json:"blockId" minLength:"1" doc:"The waiting block's id"`
		Answer  model.ChatAnswer `json:"answer" enum:"allow,allow_in_chat,deny" doc:"allow_in_chat also allows the exact same call for the rest of the chat"`
	}
}

// errNotWaiting: someone else was faster, or the chat went on.
var errNotWaiting = errors.New("this question is not open any more")

// humaAnswer answers the agent's open process while it waits, else continues the
// chat in a new run.
func (srv *Server) humaAnswer(ctx context.Context, input *AnswerInput) (*RunOutput, error) {
	if !srv.repliesAllowed(ctx) {
		return nil, huma.Error403Forbidden(errRepliesNeedAuth.Error())
	}
	runs, err := srv.runService.chatRuns(ctx, input.RunID)
	if err != nil {
		return nil, mapDomainError(ctx, err, "Failed to load chat")
	}
	last := &runs[len(runs)-1]
	blocks := srv.chatBlocks(last)
	i := slices.IndexFunc(blocks, func(b model.ChatBlock) bool { return b.ID == input.Body.BlockID })
	if last.ID != input.RunID || i < 0 || blocks[i].Status != model.ChatWaiting {
		return nil, huma.Error409Conflict(errNotWaiting.Error())
	}
	if srv.opts.AgentChats.AnswerChat(ctx, last.ID, input.Body.BlockID, input.Body.Answer) {
		return &RunOutput{Body: *last}, nil
	}
	return srv.continueChat(ctx, runs, lateAnswer(last, blocks, i, input.Body.Answer), input.Via)
}

// lateAnswer is what the agent is told once its process has ended. It makes the
// call again, which is then not asked about.
//
// It doesn't finish a run that failed because of its command, or one the chat has
// moved on from.
func lateAnswer(run *model.Run, blocks []model.ChatBlock, i int, answer model.ChatAnswer) model.ChatReply {
	asked := blocks[i]
	onlyAsked := run.EndReason != nil && *run.EndReason == model.ReasonNeedsInput
	commandFailed := slices.ContainsFunc(blocks, func(b model.ChatBlock) bool {
		return b.Kind == model.ChatCommand && b.Status == model.ChatFailed
	})
	message := "Allowed. Do it now, then go on with your work: "
	if answer == model.ChatDeny {
		message = "Not allowed. Don't do it; go on without it if you can: "
	}
	return model.ChatReply{Message: message + asked.Tool + " " + asked.Input, Answer: answer, Call: asked.Call,
		Finishes: run.Message == nil && (onlyAsked || !commandFailed)}
}

type ChatDoneEvent struct{}

const chatStreamBuffer = 256

func (srv *Server) registerChatSSE(api huma.API) {
	sse.Register(api, huma.Operation{
		OperationID: "streamChat",
		Method:      http.MethodGet,
		Path:        "/api/runs/{runId}/chat/stream",
		Summary:     "Stream a run's agent chat as SSE",
		Description: "Server-Sent Events stream of one turn's chat blocks: first every block so far, then each one again, whole, whenever it changes. A block replaces the earlier one with the same ID. Ends with `done` when the run does.",
		Tags:        []string{"Runs"},
		Errors:      []int{http.StatusNotFound, http.StatusServiceUnavailable},
		Middlewares: srv.streamGate(api, srv.requireStreamableRun),
	}, map[string]any{
		"block": model.ChatBlock{},
		"done":  ChatDoneEvent{},
	}, func(ctx context.Context, input *RunIDInput, send sse.Sender) {
		ctx, cancelShutdown := srv.withShutdown(ctx)
		defer cancelShutdown()
		ctx, cancel := context.WithTimeout(ctx, LogStreamTimeout)
		defer cancel()
		if err := srv.streamChat(ctx, input.RunID, send.Data); err != nil && ctx.Err() == nil {
			slog.Debug("Chat stream ended early", "run", input.RunID, "err", err)
		}
	})
}

// watchChat reports a run's changed blocks and then a ChatDoneEvent. The bus
// delivers in order, so every change comes before that. overflow is called when
// the reader is too slow to keep them all.
func (srv *Server) watchChat(runID string, overflow func()) (changes <-chan any, unwatch func()) {
	out := make(chan any, chatStreamBuffer)
	put := func(v any) {
		select {
		case out <- v:
		default:
			overflow()
		}
	}
	onBlock := func(e events.Event) {
		if ev, ok := e.Data.(events.ChatBlockEvent); ok && ev.RunID == runID {
			put(ev.Block)
		}
	}
	offBlock := srv.opts.EventBus.Subscribe(events.EventChatBlock, onBlock)
	offEnd := events.OnRunEnd(srv.opts.EventBus, runID, func() { put(ChatDoneEvent{}) })
	return out, func() { offBlock(); offEnd() }
}

func (srv *Server) streamChat(ctx context.Context, runID string, send func(any) error) error {
	// Subscribe before reading the snapshot, so no change falls in between.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// A viewer a whole buffer behind is cut off; reconnecting gets it everything.
	changes, unwatch := srv.watchChat(runID, cancel)
	defer unwatch()

	run, err := srv.getRunByID(ctx, runID)
	if err != nil {
		return err
	}
	for _, block := range srv.chatBlocks(run) {
		if err := send(block); err != nil {
			return err
		}
	}
	if run.Status.IsTerminal() {
		return send(ChatDoneEvent{})
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case change := <-changes:
			if err := send(change); err != nil {
				return err
			}
			if _, done := change.(ChatDoneEvent); done {
				return nil
			}
		}
	}
}
