package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/defos-ai/commander/apps/playground/internal/llm"
	bridge "github.com/defos-ai/commander/apps/playground/internal/mcp"
)

type Model interface {
	Complete(context.Context, string, []llm.Message, []llm.Tool, func(string)) (llm.Message, error)
}
type Commander interface {
	Tools() []llm.Tool
	Instructions() string
	Call(context.Context, string, json.RawMessage) (bridge.Result, error)
	Operation(context.Context, string) (bridge.Operation, error)
}

type Event struct {
	Kind, Text, ID          string
	CallID                  string
	OperationID, QuestionID string
	Answer                  string
	Operation               *bridge.Operation
	History                 []llm.Message
}
type answerRequest struct{ operationID, questionID, answer string }
type job struct {
	text, operationID string
	reviews           []reviewKey
	answerQuestions   bool
}
type turnResult struct {
	history []llm.Message
	err     error
}

type Engine struct {
	ctx           context.Context
	cancel        context.CancelFunc
	model         Model
	commander     Commander
	input         chan string
	events        chan Event
	done          chan struct{}
	watchRequests chan string
	updates       chan bridge.Operation
	answers       chan answerRequest
	wg            sync.WaitGroup
	history       []llm.Message
}

func New(ctx context.Context, model Model, commander Commander) *Engine {
	return NewWithHistory(ctx, model, commander, nil)
}

func NewWithHistory(ctx context.Context, model Model, commander Commander, history []llm.Message) *Engine {
	ctx, cancel := context.WithCancel(ctx)
	e := &Engine{ctx: ctx, cancel: cancel, model: model, commander: commander, input: make(chan string, 64), events: make(chan Event, 256), done: make(chan struct{}), watchRequests: make(chan string, 32), updates: make(chan bridge.Operation, 32), answers: make(chan answerRequest, 16), history: restoreHistory(history)}
	go e.run()
	return e
}
func (e *Engine) Events() <-chan Event { return e.events }
func (e *Engine) Close()               { e.CloseWithHistory() }

func (e *Engine) CloseWithHistory() []llm.Message {
	e.cancel()
	<-e.done
	return copyHistory(e.history)
}
func (e *Engine) Send(text string) error {
	select {
	case <-e.ctx.Done():
		return e.ctx.Err()
	case e.input <- text:
		return nil
	default:
		return errors.New("message queue is full; wait for the current reply")
	}
}

// AnswerQuestion accepts explicit operator input without parsing command text or
// sending the choice to the model first. The UI submits answer_request via API.
func (e *Engine) AnswerQuestion(operationID, questionID, answer string) error {
	if strings.TrimSpace(operationID) == "" || strings.TrimSpace(questionID) == "" || strings.TrimSpace(answer) == "" {
		return errors.New("an operation, question and non-empty answer are required")
	}
	select {
	case <-e.ctx.Done():
		return e.ctx.Err()
	case e.answers <- answerRequest{operationID, questionID, answer}:
		return nil
	default:
		return errors.New("answer queue is full; wait for the current request")
	}
}

func (e *Engine) ObserveOperation(operation bridge.Operation) error {
	select {
	case <-e.ctx.Done():
		return e.ctx.Err()
	case e.updates <- operation:
		return nil
	default:
		return errors.New("operation update queue is full; waiting for background refresh")
	}
}
func (e *Engine) emit(event Event) {
	select {
	case e.events <- event:
	case <-e.ctx.Done():
	}
}

// runState is owned by the run goroutine; only the turn goroutine's result
// crosses back, through completed.
type runState struct {
	history    []llm.Message
	pending    []job
	automatic  []job
	cancelTurn context.CancelFunc
	completed  chan turnResult
	watched    map[string]bool
	operations map[string]bridge.Operation
	seen       map[reviewKey]bool
	paused     bool
}

func (e *Engine) run() {
	s := &runState{
		history:    e.history,
		completed:  make(chan turnResult, 1),
		watched:    map[string]bool{},
		operations: map[string]bridge.Operation{},
		seen:       map[reviewKey]bool{},
	}
	e.history = nil
	defer e.finishRun(s)
	for {
		if s.cancelTurn == nil && (len(s.pending) > 0 || len(s.automatic) > 0) {
			e.startTurn(s)
		}
		select {
		case <-e.ctx.Done():
			return
		case result := <-s.completed:
			e.completeTurn(s, result)
		case id := <-e.watchRequests:
			e.startWatch(s, id)
		case answer := <-e.answers:
			s.paused = false
			e.submitAnswer(answer, s.operations)
		case text := <-e.input:
			e.handleInput(s, text)
		case operation := <-e.updates:
			e.observeUpdate(s, operation)
		}
	}
}

func (e *Engine) finishRun(s *runState) {
	e.cancel()
	if s.cancelTurn != nil {
		s.cancelTurn()
	}
	e.wg.Wait()
	select {
	case result := <-s.completed:
		s.history = result.history
	default:
	}
	e.history = copyHistory(s.history)
	close(e.events)
	close(e.done)
}

func (e *Engine) startWatch(s *runState, id string) {
	if id == "" || s.watched[id] {
		return
	}
	s.watched[id] = true
	e.wg.Add(1)
	go func() { defer e.wg.Done(); e.watch(id) }()
}

func (e *Engine) startTurn(s *runState) {
	var next job
	if len(s.pending) > 0 {
		next, s.pending = s.pending[0], s.pending[1:]
	} else {
		next, s.automatic = s.automatic[0], s.automatic[1:]
	}
	if anyFallbackQuestions(s.operations) {
		next.answerQuestions = true
	}
	ctx, cancel := context.WithCancel(e.ctx)
	s.cancelTurn = cancel
	e.emit(Event{Kind: "busy", Text: "Thinking"})
	e.wg.Add(1)
	completed := s.completed
	go func(previous []llm.Message, item job) {
		defer e.wg.Done()
		updated, err := e.turn(ctx, previous, item)
		completed <- turnResult{updated, err}
	}(append([]llm.Message(nil), s.history...), next)
}

func anyFallbackQuestions(operations map[string]bridge.Operation) bool {
	for _, operation := range operations {
		if len(fallbackQuestions(operation, time.Now())) != 0 {
			return true
		}
	}
	return false
}

func (e *Engine) completeTurn(s *runState, result turnResult) {
	s.cancelTurn()
	s.cancelTurn = nil
	s.history = result.history
	if result.err != nil && !errors.Is(result.err, context.Canceled) {
		e.emit(Event{Kind: "error", Text: result.err.Error()})
	}
	e.emit(Event{Kind: "idle"})
}

func (e *Engine) handleInput(s *runState, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	fields := strings.Fields(text)
	switch {
	case text == "/stop":
		e.stopReply(s)
	case fields[0] == "/help":
		if len(fields) == 1 {
			e.emit(Event{Kind: "notice", Text: Help})
		} else {
			e.emit(Event{Kind: "error", Text: "Usage: /help"})
		}
	case text == "/clear":
		e.clearConversation(s)
	case text == "/status":
		e.emit(Event{Kind: "notice", Text: fmt.Sprintf("MCP connected · watching %d operations · %d queued messages", len(s.operations), len(s.pending))})
	case text == "/operations":
		e.control("list_operations", map[string]any{})
	case strings.HasPrefix(text, "/watch "):
		e.resumeWatch(s, strings.TrimSpace(strings.TrimPrefix(text, "/watch ")))
	case strings.HasPrefix(text, "/run "):
		e.runAction(strings.TrimPrefix(text, "/run "))
	case strings.HasPrefix(text, "/cancel "):
		e.control("cancel_operation", map[string]any{"operation_id": strings.TrimSpace(strings.TrimPrefix(text, "/cancel "))})
	case strings.HasPrefix(text, "/answer "):
		s.paused = false
		e.answer(strings.TrimPrefix(text, "/answer "), s.operations)
	case strings.HasPrefix(text, "/"):
		e.emit(Event{Kind: "error", Text: "Unknown command. Type /help."})
	default:
		e.queueMessage(s, text)
	}
}

func (e *Engine) stopReply(s *runState) {
	s.paused = true
	notice := ""
	if s.cancelTurn != nil {
		s.cancelTurn()
		notice = "Reply stopped."
	}
	s.pending, s.automatic = nil, nil
	if s.watchingUnsettled() {
		notice = strings.TrimSpace(notice + " Model review paused; /watch <id> resumes it. Operation updates remain visible.")
	}
	if notice == "" {
		notice = "No reply is running."
	}
	e.emit(Event{Kind: "notice", Text: notice})
}

func (s *runState) watchingUnsettled() bool {
	for id := range s.watched {
		if operation, known := s.operations[id]; !known || !operation.Settled() {
			return true
		}
	}
	return false
}

func (e *Engine) clearConversation(s *runState) {
	if s.cancelTurn != nil {
		e.emit(Event{Kind: "error", Text: "Use /stop before clearing the conversation."})
		return
	}
	s.history = nil
	e.checkpoint(s.history)
	e.emit(Event{Kind: "notice", Text: "Model conversation cleared. Saved operations are unchanged."})
}

func (e *Engine) resumeWatch(s *runState, id string) {
	s.paused = false
	for key := range s.seen {
		if key.operationID == id {
			delete(s.seen, key)
		}
	}
	e.startWatch(s, id)
	if operation, ok := s.operations[id]; ok {
		s.automatic = append(s.automatic, decisions(operation, s.seen)...)
	}
	e.emit(Event{Kind: "notice", Text: "Watching operation " + id})
}

func (e *Engine) queueMessage(s *runState, text string) {
	s.paused = false
	if len(s.pending) >= 32 {
		e.emit(Event{Kind: "error", Text: "Too many queued messages; wait for a reply."})
		return
	}
	s.pending = append(s.pending, job{text: text})
	if s.cancelTurn != nil {
		e.emit(Event{Kind: "notice", Text: "Message queued; you can keep typing."})
	}
}

func (e *Engine) observeUpdate(s *runState, operation bridge.Operation) {
	if previous, ok := s.operations[operation.ID]; ok && operation.UpdatedAt.Before(previous.UpdatedAt) {
		return
	}
	if _, known := s.operations[operation.ID]; !known {
		// Opening a saved operation should not replay old operator answers.
		markAnswersSeen(operation, s.seen)
	}
	s.operations[operation.ID] = operation
	e.emit(Event{Kind: "operation", ID: operation.ID, Operation: &operation})
	if !s.paused {
		s.automatic = append(s.automatic, decisions(operation, s.seen)...)
	}
}

func markAnswersSeen(operation bridge.Operation, seen map[reviewKey]bool) {
	for _, question := range operation.Questions {
		if question.Status == bridge.QuestionAnswered {
			seen[reviewKey{operationID: operation.ID, questionID: question.ID, status: string(question.Status)}] = true
		}
	}
}

const Help = `/admin [command] — Admin UI and commands
/credentials — Show API login and MCP token (all-in-one)
/secrets — Provide secrets needed by watched operations
/operations — List saved operations
/watch <id> — Follow work and resume review
/stop — Stop the reply and clear queued messages
/clear — Clear conversation; keep saved operations
/exit — Exit Playground

Docs: ` + HelpDocsURL

const HelpDocsURL = "https://github.com/defos-ai/commander/blob/main/apps/playground/README.md#chat"
