package outbound

import "errors"

var (
	ErrUnavailable    = errors.New("controller does not accept outbound messages")
	ErrUndeclaredType = errors.New("agent does not declare this outbound message type")
	ErrTooLarge       = errors.New("outbound message exceeds 262144 bytes")
	ErrTaskEnded      = errors.New("task no longer accepts outbound messages")
	ErrConflict       = errors.New("outbound message ID already has different content")
	ErrUnknownMessage = errors.New("unknown outbound message")
)
