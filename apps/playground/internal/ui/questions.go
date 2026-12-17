package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	bridge "github.com/defos-ai/commander/apps/playground/internal/mcp"
)

type questionKey struct{ operationID, questionID string }

type pendingQuestion struct {
	key      questionKey
	question bridge.Question
}

type questionPanel struct {
	current                      *pendingQuestion
	remaining                    int
	selection                    int
	focused, editing, submitting bool
	input                        textinput.Model
	error                        string
	answered                     map[questionKey]bool
	cancel                       context.CancelFunc
	done                         <-chan struct{}
}

func (m *Model) initQuestions() {
	m.questions.input = m.input
	m.questions.input.Prompt = "Answer › "
	m.questions.input.Placeholder = "Type your answer…"
	m.questions.input.Reset()
	m.questions.input.Blur()
	m.questions.answered = make(map[questionKey]bool)
}

func (m *Model) pendingQuestions(operation bridge.Operation) []pendingQuestion {
	if operation.Terminal() {
		return nil
	}
	questions := append([]bridge.Question(nil), operation.Questions...)
	if last := operation.LastQuestion; last != nil {
		found := false
		for i := range questions {
			if questions[i].ID == last.ID {
				questions[i] = *last
				found = true
				break
			}
		}
		if !found {
			questions = append(questions, *last)
		}
	}
	var pending []pendingQuestion
	for _, question := range questions {
		key := questionKey{operation.ID, question.ID}
		if question.Pending() && !m.questions.answered[key] {
			pending = append(pending, pendingQuestion{key, question})
		}
	}
	return pending
}

func (m *Model) syncQuestion() bool {
	latest, total := m.latestQuestion()
	old := m.questions.current
	changed := (old == nil) != (latest == nil) || (old != nil && latest != nil && old.key != latest.key)
	m.questions.current = latest
	m.questions.remaining = max(0, total-1)
	if changed {
		m.questions.selection = 0
		m.questions.input.Reset()
		m.questions.error = ""
		m.questions.submitting = false
		m.questions.editing = latest != nil && len(latest.question.Options) == 0
		m.focusQuestion(latest != nil)
	}
	return changed
}

// latestQuestion returns the most recently asked pending question and the
// number of pending questions across watched operations.
func (m *Model) latestQuestion() (*pendingQuestion, int) {
	var latest *pendingQuestion
	total := 0
	for _, operation := range m.operations {
		pending := m.pendingQuestions(operation)
		count := len(pending)
		if len(operation.Questions) == 0 && count > 0 {
			count = max(count, operation.RemainingQuestions+1)
		}
		total += count
		for _, candidate := range pending {
			if latest == nil || newerQuestion(candidate, *latest) {
				copy := candidate
				latest = &copy
			}
		}
	}
	return latest, total
}

// newerQuestion orders by ask time, breaking ties by operation then question ID.
func newerQuestion(candidate, latest pendingQuestion) bool {
	if candidate.question.AskedAt.After(latest.question.AskedAt) {
		return true
	}
	return candidate.question.AskedAt.Equal(latest.question.AskedAt) &&
		(candidate.key.operationID > latest.key.operationID || candidate.key.operationID == latest.key.operationID && candidate.key.questionID > latest.key.questionID)
}

func (m *Model) focusQuestion(focused bool) {
	m.questions.focused = focused && m.questions.current != nil
	if m.secrets.open {
		m.input.Blur()
		m.questions.input.Blur()
		return
	}
	if m.questions.focused {
		m.input.Blur()
		if m.questions.editing {
			m.questions.input.Focus()
		}
	} else {
		m.questions.input.Blur()
		m.input.Focus()
	}
}

func (m *Model) questionKey(key tea.KeyMsg) bool {
	panel := &m.questions
	if m.stage != stageChat || panel.current == nil {
		return false
	}
	if key.String() == "tab" {
		m.focusQuestion(!panel.focused)
		return true
	}
	if !panel.focused || chatOwnsKey(key.String()) {
		return false
	}
	// Slash commands always address chat and leave both drafts intact.
	if key.Type == tea.KeyRunes && strings.HasPrefix(string(key.Runes), "/") && panel.input.Value() == "" {
		m.focusQuestion(false)
		return false
	}
	if panel.submitting {
		return true
	}
	options := min(4, len(panel.current.question.Options))
	switch key.String() {
	case "esc":
		panel.editing = false
		panel.input.Blur()
		return true
	case "up", "down":
		if !panel.editing {
			panel.moveSelection(key.String() == "up", options)
			return true
		}
	case "enter":
		m.answerQuestion(options)
		return true
	}
	panel.edit(key, options)
	return true
}

// chatOwnsKey reports keys that stay with chat while a question is focused.
func chatOwnsKey(key string) bool {
	switch key {
	case "ctrl+c", "ctrl+d", "pgup", "pgdown":
		return true
	}
	return false
}

func (panel *questionPanel) moveSelection(up bool, options int) {
	if up {
		panel.selection = max(0, panel.selection-1)
	} else {
		panel.selection = min(options, panel.selection+1)
	}
}

// answerQuestion submits the selected choice or the typed answer; choosing
// "Write an answer…" switches to editing instead.
func (m *Model) answerQuestion(options int) {
	panel := &m.questions
	answer := panel.input.Value()
	if !panel.editing && panel.selection < options {
		answer = panel.current.question.Options[panel.selection]
	} else if !panel.editing {
		panel.editing = true
		panel.input.Focus()
		return
	}
	if strings.TrimSpace(answer) == "" {
		panel.error = "Enter an answer."
		return
	}
	if err := m.engine.AnswerQuestion(panel.current.key.operationID, panel.current.key.questionID, answer); err != nil {
		panel.error = err.Error()
	} else {
		panel.submitting = true
		panel.error = ""
	}
}

func (panel *questionPanel) edit(key tea.KeyMsg, options int) {
	if key.Type == tea.KeyRunes && !panel.editing {
		panel.editing = true
		panel.selection = options
		panel.input.Focus()
	}
	if panel.editing {
		panel.input, _ = panel.input.Update(key)
	}
}

func (m *Model) questionView(now time.Time) string {
	panel := &m.questions
	if m.stage != stageChat || panel.current == nil || !panel.current.question.Pending() {
		return ""
	}
	question := panel.current.question
	operationID := panel.current.key.operationID
	if len(operationID) > 8 {
		operationID = operationID[:8]
	}
	header := "✷ Operator input · operation " + clean(operationID)
	if question.FallbackAt.After(now) {
		seconds := max(0, int((question.FallbackAt.Sub(now)+time.Second-1)/time.Second))
		header += fmt.Sprintf(" · %d:%02d left before model answers are allowed", seconds/60, seconds%60)
	} else {
		header += " · model answers are allowed"
	}
	lines := []string{m.color(header, ReticleGreen), ansi.Wrap(clean(question.Text), max(20, m.width-4), " ")}
	if panel.remaining > 0 {
		lines = append(lines, m.color(fmt.Sprintf("%d other question(s) waiting", panel.remaining), MutedGray))
	}
	if panel.editing {
		lines = append(lines, panel.input.View())
	} else {
		choices := append([]string{}, question.Options[:min(4, len(question.Options))]...)
		choices = append(choices, "Write an answer…")
		for i, choice := range choices {
			label := "  " + ansi.Truncate(clean(choice), max(1, m.width-6), "…")
			if i == panel.selection {
				label = "› " + strings.TrimPrefix(label, "  ")
				if panel.focused {
					label = m.color(label, ReticleGreen)
				}
			}
			lines = append(lines, label)
		}
	}
	if panel.error != "" {
		lines = append(lines, m.color("Answer failed: "+clean(panel.error), AssaultRed))
	}
	hint := "↑/↓ choose · Enter answer · type your own · Tab to chat"
	if !panel.focused {
		hint = "Chat focused · Tab to answer"
	} else if panel.submitting {
		hint = stars[m.frame%len(stars)] + " Sending answer… · Tab to chat"
	} else if panel.editing {
		hint = "Enter answer · Esc choices · Tab to chat"
	}
	lines = append(lines, m.color(hint, MutedGray))
	return strings.Join(lines, "\n")
}
