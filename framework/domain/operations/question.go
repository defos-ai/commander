package operations

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/defos-ai/commander/framework/id"
)

type QuestionStatus string

const (
	QuestionPending  QuestionStatus = "pending"
	QuestionAnswered QuestionStatus = "answered"
)

type AnswerOrigin string

const (
	AnswerOperator AnswerOrigin = "operator"
	AnswerModel    AnswerOrigin = "model"
)

func (origin AnswerOrigin) Validate() error {
	if origin != AnswerOperator && origin != AnswerModel {
		return errors.New("answer origin must be operator or model")
	}
	return nil
}

// An operation question blocks new assignments. Task questions pause their
// continuation or waiting execution; unrelated work continues.
type Question struct {
	ID         string         `json:"id"`
	Status     QuestionStatus `json:"status"`
	TaskID     string         `json:"task_id,omitempty"`
	CommandID  string         `json:"command_id,omitempty"`
	Key        string         `json:"key,omitempty"`
	Text       string         `json:"text"`
	Options    []string       `json:"options,omitempty"`
	Answer     string         `json:"answer,omitempty"`
	AnsweredBy AnswerOrigin   `json:"answered_by,omitempty"`
	AskedAt    time.Time      `json:"asked_at"`
	AnsweredAt *time.Time     `json:"answered_at,omitempty"`
	FallbackAt time.Time      `json:"fallback_at"`
}

// Pending questions block new work until an answer is saved.
func (q Question) Pending() bool { return q.Status == QuestionPending }

func (q Question) Clone() Question {
	q.Options = append([]string(nil), q.Options...)
	if q.AnsweredAt != nil {
		value := *q.AnsweredAt
		q.AnsweredAt = &value
	}
	return q
}

func (o *Operation) AskQuestion(question Question, version uint64) error {
	if o.Status.Terminal() {
		return ErrFinished
	}
	if err := question.validateNew(); err != nil {
		return err
	}
	if question.CommandID != "" && version != 0 {
		return ErrOperationConflict
	}
	replayed, err := o.replayedQuestion(question)
	if replayed || err != nil {
		return err
	}
	if err := o.pauseQuestionTask(question, version); err != nil {
		return err
	}
	question.Options = append([]string(nil), question.Options...)
	o.Questions = append(o.Questions, question)
	o.RefreshStatus()
	o.AppendEvent(QuestionAsked, question.TaskID, question.ID, "Operator intervention requested")
	o.UpdatedAt = time.Now().UTC()
	return nil
}

// replayedQuestion reports whether an execution already asked this question by
// key, and rejects a different question reusing that key or the question ID.
func (o Operation) replayedQuestion(question Question) (bool, error) {
	for _, existing := range o.Questions {
		if question.CommandID != "" && existing.CommandID == question.CommandID && existing.Key == question.Key {
			if existing.TaskID != question.TaskID || existing.Text != question.Text || !slices.Equal(existing.Options, question.Options) {
				return false, ErrOperationConflict
			}
			return true, nil
		}
		if existing.ID == question.ID {
			return false, ErrOperationConflict
		}
	}
	return false, nil
}

// pauseQuestionTask checks the question's task and hands a pending model decision
// to the operator. It is the last check before the question is recorded.
func (o *Operation) pauseQuestionTask(question Question, version uint64) error {
	if question.TaskID == "" {
		return nil
	}
	i := taskIndex(o, question.TaskID)
	if i < 0 {
		return ErrUnknownTask
	}
	task := &o.Tasks[i]
	if question.CommandID != "" {
		if task.Status != TaskRunning || task.CommandID != question.CommandID {
			return ErrOperationConflict
		}
		return nil
	}
	c := task.Continuation
	if version == 0 || c == nil || c.Version != version || c.Status != ContinuationPending || c.DecisionBy != DecisionModel {
		return fmt.Errorf("only a pending model decision can request operator intervention: %w", ErrContinuationConflict)
	}
	c.DecisionBy, c.Status, c.QuestionID = DecisionUser, ContinuationWaiting, question.ID
	c.Version++
	return nil
}

func (q Question) validateNew() error {
	if !id.Valid(q.ID) || q.TaskID != "" && !id.Valid(q.TaskID) {
		return errors.New("question and task IDs must be canonical UUIDs")
	}
	if err := q.validateExecutionFields(); err != nil {
		return err
	}
	if q.Status != QuestionPending || q.Answer != "" || q.AnsweredAt != nil || q.AnsweredBy != "" {
		return errors.New("new question must be pending without an answer")
	}
	if q.AskedAt.IsZero() || !q.FallbackAt.After(q.AskedAt) {
		return errors.New("question requires an ask time and a later model fallback time")
	}
	return q.validateTextAndOptions()
}

func (q Question) validateExecutionFields() error {
	if q.CommandID != "" || q.Key != "" {
		if !id.Valid(q.CommandID) || q.TaskID == "" {
			return errors.New("execution question requires task and command UUIDs")
		}
		if err := ValidateExecutionQuestion(q.Key, q.Text, q.Options); err != nil {
			return err
		}
	}
	return nil
}

func (q Question) validateTextAndOptions() error {
	if strings.TrimSpace(q.Text) == "" {
		return errors.New("question text must not be blank")
	}
	if len(q.Options) > 4 {
		return errors.New("questions support at most four options")
	}
	for _, option := range q.Options {
		if strings.TrimSpace(option) == "" {
			return errors.New("question options must not be blank")
		}
	}
	return nil
}

func (o *Operation) AnswerQuestion(questionID, answer string, answeredBy AnswerOrigin) error {
	if o.Status.Terminal() {
		return ErrFinished
	}
	if !id.Valid(questionID) || strings.TrimSpace(answer) == "" {
		return errors.New("answer requires a valid question ID and nonblank text")
	}
	if err := answeredBy.Validate(); err != nil {
		return err
	}
	index := slices.IndexFunc(o.Questions, func(q Question) bool { return q.ID == questionID })
	if index < 0 {
		return ErrUnknownQuestion
	}
	question := &o.Questions[index]
	now := time.Now().UTC()
	if err := question.acceptsAnswer(answer, answeredBy, now); err != nil {
		return err
	}
	if err := o.resumeQuestionTask(*question); err != nil {
		return err
	}
	question.Status, question.Answer, question.AnsweredAt, question.AnsweredBy = QuestionAnswered, answer, &now, answeredBy
	o.RefreshStatus()
	o.AppendEvent(QuestionAnsweredEvent, "", question.ID, "Answer received; planning can continue")
	o.UpdatedAt = time.Now().UTC()
	return nil
}

// acceptsAnswer checks that a pending question may take this answer from this origin now.
func (q Question) acceptsAnswer(answer string, answeredBy AnswerOrigin, now time.Time) error {
	switch q.Status {
	case QuestionAnswered:
		return ErrQuestionAnswered
	case QuestionPending:
	default:
		return errors.New("question is not pending")
	}
	if q.CommandID != "" && (len(answer) > MaxExecutionQuestionAnswerBytes || !utf8.ValidString(answer)) {
		return errors.New("execution question answer must be valid UTF-8 of at most 8192 bytes")
	}
	if q.FallbackAt.IsZero() {
		return errors.New("question has no model fallback time")
	}
	if answeredBy == AnswerModel && now.Before(q.FallbackAt) {
		return ErrQuestionOperatorWaiting
	}
	return nil
}

// resumeQuestionTask checks the question's task and hands a waiting continuation
// back to the model. It is the last check before the answer is recorded.
func (o *Operation) resumeQuestionTask(question Question) error {
	if question.TaskID == "" {
		return nil
	}
	i := taskIndex(o, question.TaskID)
	if i < 0 {
		return errors.New("question task is missing")
	}
	if question.CommandID != "" {
		if o.Tasks[i].CommandID != question.CommandID {
			return errors.New("question does not match its execution command")
		}
		return nil
	}
	c := o.Tasks[i].Continuation
	if c == nil || c.QuestionID != question.ID || c.DecisionBy != DecisionUser || c.Status != ContinuationWaiting {
		return errors.New("question does not match the waiting continuation")
	}
	c.DecisionBy, c.Status = DecisionModel, ContinuationPending
	c.Version++
	return nil
}
