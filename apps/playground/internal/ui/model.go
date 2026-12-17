package ui

import (
	"context"
	"io"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/defos-ai/commander/apps/playground/internal/chat"
	bridge "github.com/defos-ai/commander/apps/playground/internal/mcp"
	"github.com/defos-ai/commander/apps/playground/internal/state"
	"github.com/defos-ai/commander/framework/host"
	"github.com/muesli/termenv"
)

type Config struct {
	Provider, Model, BaseURL string
	AdminURL, AdminHint      string
	Keys                     map[string]string
	NoColor                  bool
	Debug                    bool
	Notices                  []string
	API                      Connection[host.BasicCredentials]
	MCP                      Connection[host.BearerCredentials]
	AllInOne                 bool
	LocalAgentCount          int
	ServeAdmin               func(context.Context, []string) (string, error)
	SaveSettings             func(state.Settings) error
	LoadProviderKey          func(provider, baseURL string) (string, error)
	SaveProviderKey          func(provider, baseURL, value string) error
	LoadHistory              func(string) (History, error)
	SaveHistory              func(string, History) error
}

type Connection[C host.Credentials] struct {
	URL         string
	Credentials C
}
type entry struct {
	kind, text    string
	callID        string
	rendered      string
	renderedWidth int
	dirty         bool
	private       bool
}
type tick time.Time
type eventMessage struct {
	event  chat.Event
	closed bool
}

type Model struct {
	setupState
	questions            questionPanel
	secrets              secretPanel
	transient            transientSecrets
	admin                adminCommandState
	ctx                  context.Context
	config               Config
	input                textinput.Model
	viewport             viewport.Model
	width, height, frame int
	entries              []entry
	commander            *bridge.Client
	engine               *chat.Engine
	busy                 bool
	activity             string
	operations           map[string]bridge.Operation
	streamIndex          int
	forceBottom          bool
	renderer             *lipgloss.Renderer
	controls             int
	markdown             *glamour.TermRenderer
	markdownWidth        int
	providerSecretCancel context.CancelFunc
	providerSecretDone   <-chan struct{}
	providerKey          providerKeyState
	settingsSaveDone     <-chan struct{}
	history              historyState
}

func New(ctx context.Context, config Config, output io.Writer) *Model {
	renderer := lipgloss.NewRenderer(output)
	profile := termenv.TrueColor
	if config.NoColor {
		profile = termenv.Ascii
	}
	renderer.SetColorProfile(profile)
	// Explicit colors avoid terminal probes competing with the keyboard reader.
	renderer.SetHasDarkBackground(true)
	input := textinput.New()
	input.Prompt = "› "
	input.CharLimit = 16000
	input.Width = 74
	input.Focus()
	m := &Model{ctx: ctx, config: config, input: input, viewport: viewport.New(78, 16), width: 80, height: 28, operations: map[string]bridge.Operation{}, streamIndex: -1, renderer: renderer}
	m.styleInput()
	m.initQuestions()
	m.setStage(stageProvider, "/help, /back, or /exit", "")
	return m
}
func (m *Model) Init() tea.Cmd {
	cmds := []tea.Cmd{textinput.Blink, nextTick()}
	if m.config.Provider != "" {
		cmds = append(cmds, func() tea.Msg { return initialProvider(m.config.Provider) })
	}
	return tea.Batch(cmds...)
}

func nextTick() tea.Cmd {
	return tea.Tick(140*time.Millisecond, func(t time.Time) tea.Msg { return tick(t) })
}

func (m *Model) Close() error {
	m.clearSecretInputs()
	m.closeSecretWork()
	for _, done := range m.providerKey.done {
		<-done
	}
	if m.settingsSaveDone != nil {
		<-m.settingsSaveDone
	}
	if m.questions.cancel != nil {
		m.questions.cancel()
		<-m.questions.done
	}
	if m.providerSecretCancel != nil {
		m.providerSecretCancel()
		<-m.providerSecretDone
	}
	if m.admin.cancel != nil {
		m.admin.cancel()
		<-m.admin.done
	}
	if m.secrets.cancel != nil {
		m.secrets.cancel()
	}
	if m.setupCancel != nil {
		m.setupCancel()
	}
	if m.engine != nil {
		final := m.engine.CloseWithHistory()
		for event := range m.engine.Events() {
			m.receive(event)
		}
		m.history.messages = final
	}
	err := m.closeHistory()
	if m.commander != nil {
		_ = m.commander.Close()
	}
	return err
}

func (m *Model) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	if cmd, handled := m.asyncResult(message); handled {
		return m, cmd
	}
	if m.stage == stageChat && m.syncQuestion() {
		m.refresh()
		if key, ok := message.(tea.KeyMsg); ok && key.String() == "enter" && !m.secrets.open {
			// Show the newly selected question before accepting an answer
			// intended for the previous one.
			return m, nil
		}
	}
	switch msg := message.(type) {
	case tick:
		m.checkHistoryError()
		m.frame++
		return m, tea.Batch(nextTick(), m.syncSecrets())
	case tea.WindowSizeMsg:
		m.resize(msg)
		return m, nil
	case eventMessage:
		return m, m.eventMessage(msg)
	case tea.MouseMsg:
		return m, m.mouse(msg)
	case tea.KeyMsg:
		if cmd, handled := m.key(msg); handled {
			return m, cmd
		}
	}
	return m, m.updateInput(message)
}

// asyncResult routes results of commands started by the model, in priority order.
func (m *Model) asyncResult(message tea.Msg) (tea.Cmd, bool) {
	if result, ok := message.(operatorAnswerResult); ok {
		return m.operatorAnswerResult(result), true
	}
	if cmd, handled := m.adminResult(message); handled {
		return cmd, true
	}
	if cmd, handled := m.secretResult(message); handled {
		return cmd, true
	}
	if result, ok := message.(transientResult); ok {
		return m.transientResult(result), true
	}
	return m.setupResult(message)
}

func (m *Model) resize(msg tea.WindowSizeMsg) {
	m.width, m.height = max(24, msg.Width), max(12, msg.Height)
	m.input.Width = max(12, m.width-8)
	m.questions.input.Width = max(12, m.width-12)
	m.refresh()
}

func (m *Model) eventMessage(msg eventMessage) tea.Cmd {
	if msg.closed {
		return tea.Quit
	}
	if msg.event.Kind == "answer_request" {
		return tea.Batch(waitEvent(m.engine), m.submitOperatorAnswer(msg.event))
	}
	m.receive(msg.event)
	return tea.Batch(waitEvent(m.engine), m.syncSecrets())
}

func (m *Model) mouse(msg tea.MouseMsg) tea.Cmd {
	if m.secrets.open {
		return nil
	}
	if msg.Action != tea.MouseActionPress {
		return nil
	}
	var direction tea.KeyType
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		direction = tea.KeyUp
	case tea.MouseButtonWheelDown:
		direction = tea.KeyDown
	default:
		return nil
	}
	if m.selecting() {
		m.navigate(tea.KeyMsg{Type: direction})
	} else if m.stage == stageChat {
		var cmd tea.Cmd
		m.viewport, cmd = m.viewport.Update(msg)
		return cmd
	}
	return nil
}

// key handles keys owned by panels, selectors and chat shortcuts. Unhandled
// keys continue to the focused text input.
func (m *Model) key(msg tea.KeyMsg) (tea.Cmd, bool) {
	if m.secrets.open {
		return m.secretKey(msg), true
	}
	if m.questionKey(msg) {
		m.refresh()
		return nil, true
	}
	if m.selecting() && m.navigate(msg) {
		return nil, true
	}
	switch msg.String() {
	case "ctrl+d":
		return tea.Quit, true
	case "ctrl+c":
		return m.interrupt(), true
	case "enter":
		return m.enter(), true
	case "up", "down", "pgup", "pgdown", "ctrl+u":
		// With native terminal selection, wheel/trackpad scrolling arrives
		// as Up/Down too. Selectors and focused forms handle these first.
		var cmd tea.Cmd
		m.viewport, cmd = m.viewport.Update(msg)
		return cmd, true
	}
	return nil, false
}

func (m *Model) interrupt() tea.Cmd {
	if m.admin.running {
		m.admin.cancel()
		return nil
	}
	if m.stage != stageChat {
		return tea.Quit
	}
	m.input.Reset()
	if m.engine != nil {
		_ = m.engine.Send("/stop")
	}
	return nil
}

func (m *Model) enter() tea.Cmd {
	value := strings.TrimSpace(m.input.Value())
	if fields := strings.Fields(value); len(fields) > 0 && fields[0] == "/secrets" {
		m.input.Reset()
		if len(fields) != 1 || m.stage != stageChat {
			m.add("notice", "Use /secrets after connecting to Commander.")
			return nil
		}
		return m.openSecrets(true)
	}
	if value == "/exit" {
		return tea.Quit
	}
	if cmd, handled := m.adminCommand(value); handled {
		return cmd
	}
	if m.localCommand(value) {
		return nil
	}
	if m.stage != stageChat {
		return m.setupInput(value)
	}
	m.input.Reset()
	if value != "" {
		m.add("user", value)
		if err := m.engine.Send(value); err != nil {
			m.add("error", err.Error())
		}
	}
	return nil
}

func (m *Model) updateInput(message tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	if m.secrets.open {
		// Secret-owned asynchronous input is routed by secretResult. A pending
		// chat clipboard read must not populate a newly opened secret field.
		return nil
	}
	if m.questions.focused && m.questions.editing {
		m.questions.input, cmd = m.questions.input.Update(message)
		return cmd
	}
	m.input, cmd = m.input.Update(message)
	return cmd
}

func waitEvent(engine *chat.Engine) tea.Cmd {
	return func() tea.Msg { event, ok := <-engine.Events(); return eventMessage{event, !ok} }
}

func (m *Model) receive(event chat.Event) {
	if event.Kind == "history" {
		m.history.messages = event.History
		m.queueHistory()
		return
	}
	defer m.queueHistory()
	if m.receiveActivity(event) {
		return
	}
	switch event.Kind {
	case "tool":
		m.activity = "Running " + event.Text
		m.addEntry(event.Kind, event.Text, event.CallID)
	case "success", "error":
		if !m.finishTool(event) {
			m.addEntry(event.Kind, event.Text, event.CallID)
		}
	case "delta":
		m.appendDelta(event.Text)
	case "operation":
		m.receiveOperation(event)
	case "question":
		// Pending questions are rendered from current operation snapshots.
	case "answer_start":
		if current := m.questions.current; current != nil && current.key == (questionKey{event.OperationID, event.QuestionID}) {
			m.questions.submitting = true
		}
	case "answer_end":
		m.answerEnded(event)
	default:
		m.add(event.Kind, event.Text)
	}
}

// receiveActivity applies busy, control and response state events.
func (m *Model) receiveActivity(event chat.Event) bool {
	switch event.Kind {
	case "control_start":
		m.controls++
		m.refresh()
	case "control_end":
		m.controls = max(0, m.controls-1)
		m.refresh()
	case "busy":
		m.busy = true
		m.activity = event.Text
		m.refresh()
	case "idle":
		m.busy = false
		m.activity = ""
		m.streamIndex = -1
		m.refresh()
	case "response":
		m.streamIndex = -1
		m.activity = "Thinking"
		m.refresh()
	case "response_end":
		m.streamIndex = -1
	default:
		return false
	}
	return true
}

func (m *Model) appendDelta(text string) {
	if m.streamIndex < 0 {
		m.add("assistant", "")
		m.streamIndex = len(m.entries) - 1
	}
	m.entries[m.streamIndex].text += text
	m.entries[m.streamIndex].dirty = true
	m.refresh()
}

func (m *Model) receiveOperation(event chat.Event) {
	if event.Operation == nil {
		return
	}
	previous, exists := m.operations[event.ID]
	if !exists || !event.Operation.UpdatedAt.Before(previous.UpdatedAt) {
		m.operations[event.ID] = *event.Operation
		m.syncQuestion()
		m.refresh()
	}
}

func (m *Model) answerEnded(event chat.Event) {
	key := questionKey{event.OperationID, event.QuestionID}
	if event.Text == "" {
		if event.Answer != "" && !m.questions.answered[key] {
			m.add("user", "Operator answer: "+event.Answer)
		}
		m.questions.answered[key] = true
		m.syncQuestion()
	} else if current := m.questions.current; current != nil && current.key == key {
		m.questions.submitting = false
		m.questions.error = event.Text
	} else {
		m.add("error", "Answer failed: "+event.Text)
	}
	m.refresh()
}

func (m *Model) finishTool(event chat.Event) bool {
	if event.CallID == "" {
		return false
	}
	for i := len(m.entries) - 1; i >= 0; i-- {
		item := &m.entries[i]
		if item.callID == event.CallID && item.kind == "tool" {
			item.kind, item.text, item.dirty = event.Kind, clean(event.Text), true
			m.refresh()
			return true
		}
	}
	return false
}

func (m *Model) add(kind, text string) {
	m.addEntry(kind, text, "")
}

func (m *Model) addEntry(kind, text, callID string) {
	m.appendEntry(kind, text, callID, false)
}

func (m *Model) appendEntry(kind, text, callID string, private bool) {
	if kind == "error" && m.stage != stageChat {
		m.setupError = clean(text)
		return
	}
	m.entries = append(m.entries, entry{kind: kind, text: clean(text), callID: callID, dirty: true, private: private})
	if len(m.entries) > 500 && m.config.SaveHistory == nil {
		m.entries = m.entries[len(m.entries)-500:]
		m.streamIndex = -1
	}
	m.forceBottom = true
	m.refresh()
	m.queueHistory()
}
func clean(text string) string {
	text = ansi.Strip(text)
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || (r >= 32 && r != 127 && !(r >= 0x80 && r <= 0x9f)) {
			return r
		}
		return -1
	}, text)
}
