// Package outbound models what agents report to systems outside Commander while
// their tasks still run, and how the controller keeps it until it is forwarded.
package outbound

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/defos-ai/commander/framework/domain"
	"github.com/defos-ai/commander/framework/domain/artifacts"
	"github.com/defos-ai/commander/framework/id"
)

// MaxMessageSize bounds one encoded message, including its envelope. Agents
// attach larger content as files.
const MaxMessageSize = 256 * 1024

// Message is one report of an agent in the envelope that systems outside
// Commander receive. The agent supplies Type, ObservedAt, Data and Files; the
// runtime and the controller supply the identities. TaskOutcome makes
// Commander's own messages.
type Message struct {
	ID          string          `json:"message_id"`
	Type        string          `json:"type"`
	AgentType   string          `json:"agent_type"`
	AgentID     string          `json:"agent"`
	OperationID string          `json:"operation_id"`
	TaskID      string          `json:"task_id"`
	ObservedAt  time.Time       `json:"observed_at"`
	Data        json.RawMessage `json:"data"`
	Files       []File          `json:"files"`
}

// File points to one file of an accepted artifact.
type File struct {
	ArtifactID string `json:"artifact_id"`
	FileID     string `json:"file_id"`
	Name       string `json:"name"`
	MediaType  string `json:"media_type"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
}

// Files lists an artifact's files as a message refers to them.
func Files(artifact artifacts.Artifact) []File {
	files := make([]File, 0, len(artifact.Files))
	for _, file := range artifact.Files {
		files = append(files, File{ArtifactID: artifact.ID, FileID: file.ID, Name: file.Name,
			MediaType: file.MediaType, Size: file.Size, SHA256: file.SHA256})
	}
	return files
}

// Validate checks the envelope and content, then the size limit, which it
// reports as ErrTooLarge.
func (m Message) Validate() error {
	if !id.Valid(m.ID) || !id.Valid(m.OperationID) || !id.Valid(m.TaskID) {
		return errors.New("outbound message requires message, operation and task UUIDs")
	}
	if err := ValidateType(m.Type); err != nil {
		return err
	}
	if err := m.validateSender(); err != nil {
		return err
	}
	if m.ObservedAt.IsZero() {
		return errors.New("outbound message requires the time of its observation")
	}
	if !utf8.Valid(m.Data) || domain.ValidateObject(m.Data) != nil {
		return errors.New("outbound message data must be a UTF-8 JSON object")
	}
	if err := validateFiles(m.Files); err != nil {
		return err
	}
	encoded, err := m.Encode()
	if err != nil {
		return err
	}
	if len(encoded) > MaxMessageSize {
		return fmt.Errorf("%w: %s has %d bytes; attach large content as files", ErrTooLarge, m.Type, len(encoded))
	}
	return nil
}

// validateSender lets only Commander say that a task ended.
func (m Message) validateSender() error {
	if m.Type == TaskFinishedType {
		if m.AgentType != Commander || m.AgentID != Commander {
			return errors.New("only Commander reports that a task finished")
		}
		return nil
	}
	if !id.ValidType(m.AgentType) || !id.ValidAgent(m.AgentID) {
		return errors.New("outbound message requires a valid agent type and agent ID")
	}
	return nil
}

func validateFiles(files []File) error {
	names := make(map[string]bool, len(files))
	for _, file := range files {
		if !id.Valid(file.ArtifactID) {
			return errors.New("outbound message file requires an artifact UUID")
		}
		if utf8.RuneCountInString(file.Name) > 200 {
			return errors.New("outbound message file name must contain at most 200 characters")
		}
		stored := artifacts.ArtifactFile{ID: file.FileID, Name: file.Name, MediaType: file.MediaType, Size: file.Size, SHA256: file.SHA256}
		if err := stored.Validate(); err != nil {
			return fmt.Errorf("outbound message file: %w", err)
		}
		if names[file.Name] {
			return errors.New("outbound message files require unique names")
		}
		names[file.Name] = true
	}
	return nil
}

// Encode returns the bytes that are forwarded. Text such as HTML stays readable
// rather than growing through escapes.
func (m Message) Encode() ([]byte, error) {
	m.ObservedAt = m.ObservedAt.UTC()
	if m.Files == nil {
		m.Files = []File{}
	}
	var output bytes.Buffer
	encoder := json.NewEncoder(&output)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(m); err != nil {
		return nil, fmt.Errorf("encode outbound message: %w", err)
	}
	return bytes.TrimSuffix(output.Bytes(), []byte("\n")), nil
}

func (m Message) Clone() Message {
	m.Data = bytes.Clone(m.Data)
	m.Files = slices.Clone(m.Files)
	return m
}

// Equal compares what would be forwarded.
func (m Message) Equal(other Message) bool {
	left, leftErr := m.Encode()
	right, rightErr := other.Encode()
	return leftErr == nil && rightErr == nil && bytes.Equal(left, right)
}
