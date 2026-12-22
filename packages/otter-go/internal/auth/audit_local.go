// Local audit shim so the auth package can write audit rows without
// importing internal/audit (which would cycle: audit → auth → audit).
// AuditRecorder is intentionally the same shape as audit.Recorder so
// *dbq.Queries satisfies both implicitly.
package auth

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
)

type AuditRecorder interface {
	InsertAuditLog(ctx context.Context, arg dbq.InsertAuditLogParams) error
}

// auditAuth records an audit row scoped to this package. action +
// targetID describe what happened; subject is the principal we have
// in hand (often built mid-flow, e.g. login resolves it from the
// bcrypt check before the JWT exists). success defaults to true;
// failure path callers pass false.
//
// Failures from InsertAuditLog are intentionally swallowed — the
// mutation has already committed by the time we record. We don't
// have a per-handler logger here so swallowed errors land in
// slog.Default() via the dbq layer's own error path (if any). For
// the auth surface where the audit trail is load-bearing, prefer
// callers verifying their AuditRecorder is non-nil at startup.
func (h *Handler) auditAuth(
	ctx context.Context,
	action, targetID string,
	subject *uuid.UUID,
	subjectLabel string,
	success bool,
	metadata map[string]any,
) {
	if h.Audit == nil {
		return
	}
	params := dbq.InsertAuditLogParams{
		Action:  action,
		Success: success,
	}
	if targetID != "" {
		t := targetID
		params.TargetID = &t
		tt := "auth"
		params.TargetType = &tt
	}
	if subject != nil && *subject != uuid.Nil {
		s := *subject
		params.ActorUserID = &s
	}
	if subjectLabel != "" {
		l := subjectLabel
		params.ActorLabel = &l
	}
	if metadata != nil {
		if b, err := json.Marshal(metadata); err == nil {
			params.MetadataJson = b
		}
	}
	_ = h.Audit.InsertAuditLog(ctx, params)
}

// failAudit lazily builds the limiter that bounds failure rows; the zero
// value is ready to use.
type failAudit struct {
	once    sync.Once
	limiter *auditLimiter
}

// auditLoginFailure records a refused sign-in with a fixed reason and the
// source address. uid is the account it was aimed at, not a proven actor.
// Rows are bounded per source and overall; dropped ones are counted on the
// next row. too_many_attempts is always written (at most once per account
// and window).
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AU-2 / AU-3 (Event Logging / Content) — failed sign-in: reason, source, target account
// - NIST 800-53: AU-4 (Audit Log Storage Capacity) — failure rows bounded per window
func (h *Handler) auditLoginFailure(r *http.Request, action, reason string, uid *uuid.UUID, meta map[string]any) {
	if h.Audit == nil {
		return
	}
	h.failAudit.once.Do(func() { h.failAudit.limiter = newAuditLimiter(20, 200, 4096, time.Minute) })
	ip := sourceIP(r)
	ok, suppressed := h.failAudit.limiter.allow(ip, reason, time.Now())
	if !ok {
		if reason != "too_many_attempts" {
			return
		}
		suppressed = h.failAudit.limiter.takeSuppressed()
	}
	meta["reason"] = reason
	if len(suppressed) > 0 {
		meta["suppressed"] = suppressed
	}
	label, tt := "anonymous", "auth"
	p := dbq.InsertAuditLogParams{Action: action, ActorLabel: &label, TargetType: &tt, Success: false}
	if uid != nil {
		t := uid.String()
		p.TargetID = &t
	}
	if ip != "" {
		p.ActorIP = &ip
	}
	if b, err := json.Marshal(meta); err == nil {
		p.MetadataJson = b
	}
	if err := h.Audit.InsertAuditLog(r.Context(), p); err != nil {
		slog.Error("audit_write_failed", "action", action, "err", err.Error())
	}
}
