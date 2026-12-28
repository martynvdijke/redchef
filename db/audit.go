package db

import (
	"database/sql"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"
)

// AuditEntry is one append-only row in the account/operation audit trail.
// Metadata is stored as a JSON object string and exposed as json.RawMessage.
type AuditEntry struct {
	ID            int64           `json:"id"`
	CreatedAt     time.Time       `json:"created_at"`
	ActorType     string          `json:"actor_type"`
	ActorID       string          `json:"actor_id"`
	ActorUsername string          `json:"actor_username"`
	ActorRole     string          `json:"actor_role"`
	AuthMethod    string          `json:"auth_method"`
	IP            string          `json:"ip"`
	UserAgent     string          `json:"user_agent"`
	Action        string          `json:"action"`
	EntityType    string          `json:"entity_type"`
	EntityID      string          `json:"entity_id"`
	Summary       string          `json:"summary"`
	Metadata      json.RawMessage `json:"metadata"`
	Outcome       string          `json:"outcome"`
	HTTPStatus    int             `json:"http_status"`
}

// AuditFilter narrows ListAudit. Empty fields are ignored. From/To are
// inclusive YYYY-MM-DD dates (or RFC3339 timestamps).
type AuditFilter struct {
	Actor      string
	Action     string
	EntityType string
	EntityID   string
	IP         string
	Outcome    string
	From       string
	To         string
	Limit      int
	Offset     int
}

func truncAudit(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	// Trim at a rune boundary when possible.
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// RecordAudit inserts one audit row. Metadata must already be safe (no
// secrets); a non-JSON or empty value is replaced with "{}". The created_at
// timestamp is always SQLite's UTC CURRENT_TIMESTAMP.
func RecordAudit(e AuditEntry) (int64, error) {
	if DB == nil {
		return 0, sql.ErrConnDone
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	if e.ActorType == "" {
		e.ActorType = "anonymous"
	}
	if e.AuthMethod == "" {
		e.AuthMethod = "none"
	}
	if e.Outcome == "" {
		e.Outcome = "success"
	}
	meta := strings.TrimSpace(string(e.Metadata))
	if meta == "" || !json.Valid([]byte(meta)) {
		meta = "{}"
	}
	meta = truncAudit(meta, 8000)
	if len(meta) < 2 {
		meta = "{}"
	}

	res, err := DB.Exec(`
		INSERT INTO audit_log (
			created_at, actor_type, actor_id, actor_username, actor_role,
			auth_method, ip, user_agent, action, entity_type, entity_id,
			summary, metadata, outcome, http_status
		) VALUES (datetime('now'), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		truncAudit(e.ActorType, 32),
		truncAudit(e.ActorID, 64),
		truncAudit(e.ActorUsername, 256),
		truncAudit(e.ActorRole, 32),
		truncAudit(e.AuthMethod, 32),
		truncAudit(e.IP, 64),
		truncAudit(e.UserAgent, 256),
		truncAudit(e.Action, 128),
		truncAudit(e.EntityType, 64),
		truncAudit(e.EntityID, 128),
		truncAudit(e.Summary, 512),
		meta,
		truncAudit(e.Outcome, 16),
		e.HTTPStatus,
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ListAudit returns audit entries newest first plus the total match count.
func ListAudit(f AuditFilter) ([]AuditEntry, int, error) {
	if DB == nil {
		return nil, 0, sql.ErrConnDone
	}
	var where []string
	var args []any
	if v := strings.TrimSpace(f.Actor); v != "" {
		where = append(where, "(actor_username LIKE ? OR actor_id = ?)")
		args = append(args, "%"+v+"%", v)
	}
	if v := strings.TrimSpace(f.Action); v != "" {
		where = append(where, "action = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.EntityType); v != "" {
		where = append(where, "entity_type = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.EntityID); v != "" {
		where = append(where, "entity_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.IP); v != "" {
		where = append(where, "ip = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.Outcome); v != "" {
		where = append(where, "outcome = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(f.From); v != "" {
		if t, ok := parseAuditBound(v, false); ok {
			where = append(where, "created_at >= ?")
			args = append(args, t)
		}
	}
	if v := strings.TrimSpace(f.To); v != "" {
		if t, ok := parseAuditBound(v, true); ok {
			where = append(where, "created_at <= ?")
			args = append(args, t)
		}
	}

	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := DB.QueryRow("SELECT COUNT(*) FROM audit_log"+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}

	query := `SELECT id, created_at, actor_type, actor_id, actor_username, actor_role,
		auth_method, ip, user_agent, action, entity_type, entity_id, summary,
		metadata, outcome, http_status
		FROM audit_log` + clause + ` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)

	rows, err := DB.Query(query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	entries := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		var created, meta string
		if err := rows.Scan(&e.ID, &created, &e.ActorType, &e.ActorID, &e.ActorUsername,
			&e.ActorRole, &e.AuthMethod, &e.IP, &e.UserAgent, &e.Action, &e.EntityType,
			&e.EntityID, &e.Summary, &meta, &e.Outcome, &e.HTTPStatus); err != nil {
			return nil, 0, err
		}
		e.CreatedAt, _ = parseTime(created)
		if !json.Valid([]byte(meta)) || strings.TrimSpace(meta) == "" {
			meta = "{}"
		}
		e.Metadata = json.RawMessage(meta)
		entries = append(entries, e)
	}
	return entries, total, rows.Err()
}

// parseAuditBound converts a date or RFC3339 filter value into the SQLite
// datetime text format used by audit_log.created_at. A plain YYYY-MM-DD To
// bound covers the whole day.
func parseAuditBound(v string, endOfDay bool) (string, bool) {
	if t, err := time.Parse("2006-01-02", v); err == nil {
		if endOfDay {
			t = t.Add(24*time.Hour - time.Second)
		}
		return t.UTC().Format("2006-01-02 15:04:05"), true
	}
	if t, err := parseTime(v); err == nil {
		return t.UTC().Format("2006-01-02 15:04:05"), true
	}
	return "", false
}

// AuditCount returns the number of audit rows (used by tests/health checks).
func AuditCount() (int, error) {
	if DB == nil {
		return 0, sql.ErrConnDone
	}
	var n int
	err := DB.QueryRow("SELECT COUNT(*) FROM audit_log").Scan(&n)
	return n, err
}
