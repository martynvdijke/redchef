package handlers

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"redchef/db"
)

// ── Audit helpers ──
//
// Every explicit audit call goes through auditRequest. A per-request state
// object lets the fallback middleware in main.go know an explicit record was
// already written, so a mutation is logged once, with full business context
// when a handler provides it and with a generic row otherwise.

type auditStateKey struct{}

type auditRequestState struct {
	mu      sync.Mutex
	audited bool
}

func withAuditState(r *http.Request) (*http.Request, *auditRequestState) {
	state := &auditRequestState{}
	return r.WithContext(context.WithValue(r.Context(), auditStateKey{}, state)), state
}

func markRequestAudited(r *http.Request) {
	if state, ok := r.Context().Value(auditStateKey{}).(*auditRequestState); ok && state != nil {
		state.mu.Lock()
		state.audited = true
		state.mu.Unlock()
	}
}

func requestWasAudited(state *auditRequestState) bool {
	if state == nil {
		return false
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.audited
}

// auditClientIP returns the caller address using the app's existing
// trusted-proxy-aware helper (proxy headers are only honoured when the direct
// peer is a private/loopback address). X-Forwarded-For is never trusted from
// arbitrary public peers.
func auditClientIP(r *http.Request) string {
	return deviceClientIP(r)
}

type AuditEvent struct {
	Action     string
	EntityType string
	EntityID   string
	Summary    string
	Metadata   map[string]any
	Outcome    string
	HTTPStatus int

	// Optional overrides used when there is no authenticated actor (failed
	// logins, anonymous account deletion) or when the auth method differs.
	ActorType     string
	ActorID       string
	ActorUsername string
	ActorRole     string
	AuthMethod    string
}

// resolveAuditActor snapshots the current actor for the request.
func resolveAuditActor(r *http.Request) (actorType, actorID, actorUsername, actorRole, authMethod string) {
	userID := getUserID(r)
	if userID == 0 {
		return "anonymous", "", "", "", "none"
	}
	actorID = strconv.FormatInt(userID, 10)
	actorType = "user"
	actorUsername = "user #" + actorID
	actorRole = r.Header.Get("X-User-Role")
	if user, err := db.GetUserByID(userID); err == nil && user != nil {
		if user.Email != "" {
			actorUsername = user.Email
		} else if user.Username != "" {
			actorUsername = user.Username
		}
		if user.Role != "" {
			actorRole = user.Role
		}
	}
	if actorRole == "admin" {
		actorType = "admin"
	}
	authMethod = "session"
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Authorization"))), "bearer ") {
		authMethod = "api_token"
	}
	return
}

// auditActorName returns a snapshot label for the current actor, for use in
// human-readable summaries.
func auditActorName(r *http.Request) string {
	_, _, name, _, _ := resolveAuditActor(r)
	if name == "" {
		return "anonymous"
	}
	return name
}

// auditRequest writes one explicit audit row and marks the request as audited.
// It never fails the calling handler; write errors are logged.
func auditRequest(r *http.Request, ev AuditEvent) {
	actorType, actorID, actorUsername, actorRole, authMethod := resolveAuditActor(r)
	if ev.ActorType != "" {
		actorType = ev.ActorType
	}
	if ev.ActorID != "" {
		actorID = ev.ActorID
	}
	if ev.ActorUsername != "" {
		actorUsername = ev.ActorUsername
	}
	if ev.ActorRole != "" {
		actorRole = ev.ActorRole
	}
	if ev.AuthMethod != "" {
		authMethod = ev.AuthMethod
	}

	outcome := ev.Outcome
	if outcome == "" {
		outcome = "success"
	}
	meta := "{}"
	if len(ev.Metadata) > 0 {
		if b, err := json.Marshal(ev.Metadata); err == nil {
			meta = string(b)
		}
	}
	summary := ev.Summary
	if summary == "" {
		who := actorUsername
		if who == "" {
			who = actorType
		}
		summary = who + " " + ev.Action
		if ev.EntityType != "" {
			summary += " " + ev.EntityType
			if ev.EntityID != "" {
				summary += " #" + ev.EntityID
			}
		}
	}

	_, err := db.RecordAudit(db.AuditEntry{
		ActorType:     actorType,
		ActorID:       actorID,
		ActorUsername: actorUsername,
		ActorRole:     actorRole,
		AuthMethod:    authMethod,
		IP:            auditClientIP(r),
		UserAgent:     r.UserAgent(),
		Action:        ev.Action,
		EntityType:    ev.EntityType,
		EntityID:      ev.EntityID,
		Summary:       summary,
		Metadata:      json.RawMessage(meta),
		Outcome:       outcome,
		HTTPStatus:    ev.HTTPStatus,
	})
	if err != nil {
		log.Printf("[audit] failed to record %s: %v", ev.Action, err)
	}
	markRequestAudited(r)
}

// auditFailure is a small shorthand for recorded failed/denied outcomes.
func auditFailure(r *http.Request, action, entityType, entityID, summary string, status int, meta map[string]any) {
	auditRequest(r, AuditEvent{
		Action:     action,
		EntityType: entityType,
		EntityID:   entityID,
		Summary:    summary,
		Metadata:   meta,
		Outcome:    "failure",
		HTTPStatus: status,
	})
}

// ── Fallback middleware ──

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// isAuditableRequest reports whether a request is a mutation that must never
// be silently unaudited. State-changing GET endpoints (OIDC callback/logout,
// device pairing) are included.
func isAuditableRequest(r *http.Request) bool {
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	if r.Method == http.MethodGet {
		switch r.URL.Path {
		case "/api/auth/oidc/callback", "/api/auth/oidc/logout":
			return true
		}
	}
	return false
}

// AuditFallback ensures every mutating request writes an audit row. Handlers
// with explicit auditRequest calls mark the request, so only requests that
// produced no explicit record get a generic http.<method>.<route> row.
func AuditFallback(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isAuditableRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		r, state := withAuditState(r)
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)

		if requestWasAudited(state) {
			return
		}
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		route := r.Pattern
		if route == "" {
			route = r.Method + " " + r.URL.Path
		}
		if i := strings.IndexByte(route, ' '); i > 0 {
			route = route[i+1:]
		}
		outcome := "success"
		switch {
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			outcome = "denied"
		case status >= 400:
			outcome = "failure"
		}
		action := "http." + strings.ToLower(r.Method) + "." + route
		auditRequest(r, AuditEvent{
			Action:     action,
			Summary:    strings.ToLower(r.Method) + " " + route + " (" + strconv.Itoa(status) + ")",
			Metadata:   map[string]any{"method": r.Method, "route": route, "http_status": status},
			Outcome:    outcome,
			HTTPStatus: status,
		})
	})
}

// ── Admin query API ──

// AdminListAuditLog serves GET /api/admin/audit. It returns paginated audit
// entries newest-first with actor/action/entity/ip/status/date filters.
func AdminListAuditLog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	parseInt := func(s string, def int) int {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n >= 0 {
			return n
		}
		return def
	}
	limit := parseInt(q.Get("limit"), 50)
	if limit == 0 || limit > 500 {
		limit = 50
	}
	filter := db.AuditFilter{
		Actor:      q.Get("actor"),
		Action:     q.Get("action"),
		EntityType: q.Get("entity_type"),
		EntityID:   q.Get("entity_id"),
		IP:         q.Get("ip"),
		Outcome:    q.Get("status"),
		From:       q.Get("from"),
		To:         q.Get("to"),
		Limit:      limit,
		Offset:     parseInt(q.Get("offset"), 0),
	}
	if filter.Outcome == "" {
		filter.Outcome = q.Get("outcome")
	}

	entries, total, err := db.ListAudit(filter)
	if err != nil {
		jsonError(w, "failed to load audit log", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"entries": entries,
		"total":   total,
		"limit":   filter.Limit,
		"offset":  filter.Offset,
	})
}
