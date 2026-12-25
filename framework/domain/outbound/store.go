package outbound

import "context"

// Store keeps accepted messages in the controller database, with the task that
// reported them, before anything confirms them to the agent.
type Store interface {
	// Append saves a message that still has to be forwarded. Repeating the same
	// message succeeds without another copy; the same ID with other content
	// returns ErrConflict. An error can follow a saved message: repeat the
	// identical append before confirming it.
	Append(ctx context.Context, message Message) error
	// Pending returns up to limit messages that are not marked as forwarded, in
	// no particular order, leaving out those of the named agent types. The limit
	// follows domain.ValidatePageLimit.
	Pending(ctx context.Context, exceptAgentTypes []string, limit int) ([]Message, error)
	// MarkForwarded keeps the message but removes it from Pending. Repeating it
	// succeeds. An unknown message returns ErrUnknownMessage.
	MarkForwarded(ctx context.Context, message Message) error
}
