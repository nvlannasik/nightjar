package approval

import (
	"context"
	"log/slog"

	"github.com/nvlannasik/nightjar/internal/agent/cluster"
	"github.com/nvlannasik/nightjar/internal/agent/incidents"
	"github.com/nvlannasik/nightjar/internal/agent/remediation"
	wire "github.com/nvlannasik/nightjar/pkg/llm"
)

// Recaller is intake.WorkerDeps.Remediations (TS recallRemediations): what was done about this alert before,
// read under the scope the alert's cluster resolves to.
func Recaller(st *remediation.Store, reg cluster.Registry) func(ctx context.Context, labels map[string]string) string {
	return func(ctx context.Context, labels map[string]string) string {
		return remediation.Recall(ctx, st, labels, incidents.ResolveScope(labels, reg))
	}
}

// Appender is *memory.Conversation.
type Appender interface {
	Append(ctx context.Context, thread string, msg wire.Message) error
}

// NoteIn is Flow.Note over the thread's conversation memory (TS noteInThread): remediation lifecycle events
// happen OUTSIDE the LLM conversation, so they are appended as a `[system note]` assistant message and a
// follow-up stays coherent (the model once promised "I'll open an approval card" right after the server
// refused one, because it never saw the refusal). A failed append is only logged. Callers that must not race
// a turn on the same thread serialise through the thread queue; the Append itself is not atomic.
func NoteIn(m Appender) func(ctx context.Context, thread, note string) {
	return func(ctx context.Context, thread, note string) {
		if err := m.Append(ctx, thread, wire.Message{Role: "assistant", Content: wire.Content{Text: wire.SystemNotePrefix + note}}); err != nil {
			slog.WarnContext(ctx, "[remediation] could not note an event in the thread", "thread", thread, "err", err)
		}
	}
}
