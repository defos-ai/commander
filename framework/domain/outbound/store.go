package outbound

import "context"

// Store keeps accepted messages in the controller database, with the task that
// reported them, before anything confirms them to the agent.
type Store interface {
	// Append saves a message that still has to be forwarded. Repeating the same
	// message succeeds without another copy; the same ID with other content
	// returns ErrConflict. An error can follow a saved message: repeat the
	// identical append before confirming it. After Finish a new message returns
	// ErrTaskEnded.
	Append(ctx context.Context, message Message) error
	// Finish closes a task for agents' messages and saves Commander's own message
	// with the outcome and the number of messages accepted before it, together.
	// Repeating an outcome succeeds without another message; another outcome of
	// the same task gets its own, with the same number.
	Finish(ctx context.Context, outcome TaskOutcome) error
	// Pending returns up to limit messages that are not marked as forwarded, in
	// no particular order, leaving out those of the named agent types. The limit
	// follows domain.ValidatePageLimit.
	Pending(ctx context.Context, exceptAgentTypes []string, limit int) ([]Message, error)
	// MarkForwarded keeps the message but removes it from Pending. Repeating it
	// succeeds. An unknown message returns ErrUnknownMessage.
	MarkForwarded(ctx context.Context, message Message) error
	// Watch remembers an operation until Unwatch, so that a later controller can
	// find outcomes that this one didn't get to. Repeating either succeeds.
	Watch(ctx context.Context, operationID string) error
	Unwatch(ctx context.Context, operationID string) error
	// Watched lists the remembered operations in no particular order.
	Watched(ctx context.Context) ([]string, error)
}
