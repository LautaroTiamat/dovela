package dovela

import (
	"context"
	"log/slog"

	"github.com/LautaroTiamat/dovela/internal/ui"
)

// docsAudit records an action taken in the docs UI: a sign-in (failed or
// not), a sign-out, a traced send, a simulation, dead letters requeued or
// discarded, or a scheduled task run, paused or resumed. It holds no
// credential: only who (the subject of a single sign-on reader), how they
// signed in, what operation, topic and dead letters, or task, the resulting
// status and the client address, and the subject that a simulation ran as
// when the reader chose one ("simulated_as"; with the reason
// "no_simulate_as_role" the docs refused the choice and nothing ran).
//
// With the audit log on (AUDIT_LOG, WithAuditSink) the action becomes an
// AuditEvent whose Action is "docs." followed by the kind ("docs.signin",
// "docs.signin_failed", "docs.signout", "docs.send", "docs.simulate",
// "docs.dead_letters_requeue", "docs.dead_letters_discard", "docs.task_run",
// "docs.task_pause", "docs.task_resume").
// Otherwise it is logged at Info level as "docs action", with the reason of
// a failed sign-in ("invalid_key", "sso_failed", or "no_read_role" for a
// reader of single sign-on who holds none of the read roles: their subject
// is recorded, and the status is 403).
func (s *Server) docsAudit(ctx context.Context, a ui.Action) {
	if s.auditing() {
		actor := a.Subject
		if actor == "" && a.Method == ui.MethodKey && a.Kind != ui.ActionSignInFailed {
			actor = "docs-key" // the shared access key names nobody
		}
		scheme := ""
		if a.Method != "" {
			scheme = "docs-" + a.Method // docs-key or docs-sso
		}
		s.audit(ctx, AuditEvent{
			Action:    "docs." + a.Kind,
			Actor:     actor,
			Scheme:    scheme,
			Operation: a.Operation,
			Status:    a.Status,
			ClientIP:  a.ClientIP,
			Reason:    a.Reason,
			Topic:     a.Topic,
			IDs:       a.IDs,
			Count:     a.Count,
			Task:      a.Task,

			SimulatedAs: a.SimulatedAs,
		})
		return
	}
	attrs := []slog.Attr{
		slog.String("kind", a.Kind),
		slog.String("method", a.Method),
		slog.String("subject", a.Subject),
		slog.String("operation", a.Operation),
		slog.Int("status", a.Status),
		slog.String("ip", a.ClientIP),
	}
	if a.Reason != "" {
		attrs = append(attrs, slog.String("reason", a.Reason))
	}
	if a.Topic != "" {
		attrs = append(attrs, slog.String("topic", a.Topic), slog.Any("ids", a.IDs), slog.Int("count", a.Count))
	}
	if a.Task != "" {
		attrs = append(attrs, slog.String("task", a.Task))
	}
	if a.SimulatedAs != "" {
		attrs = append(attrs, slog.String("simulated_as", a.SimulatedAs))
	}
	s.settings.logger.LogAttrs(ctx, slog.LevelInfo, "docs action", attrs...)
}
