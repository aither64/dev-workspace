package agentbackend

import "context"

// QueueWait identifies the head of the native queue and the active turn
// blocking it. A zero value means there is no such pair.
type QueueWait struct {
	Head, Turn string
}

// QueueNotices is optional. Only adapters with durable exact-turn delivery
// can implement it. A reminder never starts or resumes work or consumes input.
// Callers hold ordinary mutation admission for RemindQueue, not ObserveQueue.
// A false result defers the reminder until the next relevant change.
type QueueNotices interface {
	ObserveQueue(ctx context.Context, thread string) (QueueWait, error)
	RemindQueue(ctx context.Context, thread, cwd string, wait QueueWait) (bool, error)
}
