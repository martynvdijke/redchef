package db

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func setupAuditDB(t *testing.T) func() {
	t.Helper()
	path := "/tmp/redchef_audit_test.db"
	if err := Init(path); err != nil {
		t.Fatalf("init audit db: %v", err)
	}
	return func() {
		if DB != nil {
			DB.Close()
			DB = nil
		}
		os.Remove(path)
		os.Remove(path + "-wal")
		os.Remove(path + "-shm")
	}
}

func TestAuditLogSchemaAndIndexes(t *testing.T) {
	cleanup := setupAuditDB(t)
	defer cleanup()

	var name string
	if err := DB.QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name='audit_log'").Scan(&name); err != nil {
		t.Fatalf("audit_log table missing: %v", err)
	}
	wantCols := []string{"id", "created_at", "actor_type", "actor_id", "actor_username", "actor_role",
		"auth_method", "ip", "user_agent", "action", "entity_type", "entity_id", "summary", "metadata",
		"outcome", "http_status"}
	rows, err := DB.Query("PRAGMA table_info(audit_log)")
	if err != nil {
		t.Fatalf("table_info: %v", err)
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var colName, colType string
		var notNull, pk int
		var dflt interface{}
		if err := rows.Scan(&cid, &colName, &colType, &notNull, &dflt, &pk); err != nil {
			t.Fatalf("scan table_info: %v", err)
		}
		cols[colName] = true
	}
	for _, c := range wantCols {
		if !cols[c] {
			t.Errorf("audit_log missing column %q", c)
		}
	}

	wantIdx := []string{
		"idx_audit_log_created_at",
		"idx_audit_log_actor_username",
		"idx_audit_log_actor_id",
		"idx_audit_log_action",
		"idx_audit_log_entity",
		"idx_audit_log_ip",
	}
	for _, idx := range wantIdx {
		var n int
		if err := DB.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?", idx).Scan(&n); err != nil || n != 1 {
			t.Errorf("index %q missing (n=%d err=%v)", idx, n, err)
		}
	}
}

func TestRecordAuditAndListFilters(t *testing.T) {
	cleanup := setupAuditDB(t)
	defer cleanup()

	id1, err := RecordAudit(AuditEntry{
		ActorType: "admin", ActorID: "1", ActorUsername: "alice@example.com", ActorRole: "admin",
		AuthMethod: "session", IP: "203.0.113.5", UserAgent: "TestAgent/1.0",
		Action: "post.create", EntityType: "post", EntityID: "12",
		Summary: "alice created post #12", Metadata: json.RawMessage(`{"title":"Soup"}`),
		Outcome: "success", HTTPStatus: 201,
	})
	if err != nil {
		t.Fatalf("RecordAudit 1: %v", err)
	}
	_, err = RecordAudit(AuditEntry{
		ActorType: "anonymous", ActorUsername: "bob@example.com", AuthMethod: "password",
		IP: "198.51.100.9", Action: "auth.login.failure", EntityType: "user", EntityID: "2",
		Summary: "bob failed login", Metadata: json.RawMessage(`{"reason":"invalid_password"}`),
		Outcome: "failure", HTTPStatus: 401,
	})
	if err != nil {
		t.Fatalf("RecordAudit 2: %v", err)
	}
	// Invalid metadata is normalised to an empty JSON object.
	_, err = RecordAudit(AuditEntry{
		ActorType: "user", ActorID: "3", ActorUsername: "carol@example.com",
		Action: "comment.create", EntityType: "comment", EntityID: "7",
		Metadata: json.RawMessage(`not-json`),
	})
	if err != nil {
		t.Fatalf("RecordAudit 3: %v", err)
	}

	entries, total, err := ListAudit(AuditFilter{})
	if err != nil {
		t.Fatalf("ListAudit all: %v", err)
	}
	if total != 3 || len(entries) != 3 {
		t.Fatalf("expected 3 entries, got total=%d len=%d", total, len(entries))
	}
	if entries[0].ID != id1 && entries[0].Action != "comment.create" {
		t.Errorf("expected newest first, got first action %q", entries[0].Action)
	}
	if entries[2].ID != id1 {
		t.Errorf("expected oldest entry id %d last, got %d", id1, entries[2].ID)
	}
	if entries[0].CreatedAt.IsZero() {
		t.Error("created_at was not parsed")
	}
	if string(entries[0].Metadata) != "{}" {
		t.Errorf("invalid metadata should be normalised to {}, got %q", string(entries[0].Metadata))
	}

	byActor, total, err := ListAudit(AuditFilter{Actor: "alice"})
	if err != nil || total != 1 || len(byActor) != 1 || byActor[0].EntityID != "12" {
		t.Fatalf("actor filter failed: total=%d len=%d err=%v", total, len(byActor), err)
	}
	byAction, total, _ := ListAudit(AuditFilter{Action: "auth.login.failure"})
	if total != 1 || byAction[0].Outcome != "failure" || byAction[0].IP != "198.51.100.9" {
		t.Fatalf("action filter failed: %+v total=%d", byAction, total)
	}
	byEntity, total, _ := ListAudit(AuditFilter{EntityType: "post", EntityID: "12"})
	if total != 1 || byEntity[0].ActorUsername != "alice@example.com" {
		t.Fatalf("entity filter failed: total=%d %+v", total, byEntity)
	}
	byIP, total, _ := ListAudit(AuditFilter{IP: "203.0.113.5"})
	if total != 1 || byIP[0].Action != "post.create" {
		t.Fatalf("ip filter failed: total=%d", total)
	}
	byOutcome, total, _ := ListAudit(AuditFilter{Outcome: "failure"})
	if total != 1 || byOutcome[0].Action != "auth.login.failure" {
		t.Fatalf("outcome filter failed: total=%d", total)
	}

	today := entries[0].CreatedAt
	from := today.Add(-24 * time.Hour).Format("2006-01-02")
	to := today.Add(24 * time.Hour).Format("2006-01-02")
	_, total, err = ListAudit(AuditFilter{From: from, To: to})
	if err != nil || total != 3 {
		t.Fatalf("date range filter failed: total=%d err=%v", total, err)
	}
	_, total, _ = ListAudit(AuditFilter{From: "2099-01-01"})
	if total != 0 {
		t.Errorf("future from filter should match nothing, got %d", total)
	}

	limited, total, err := ListAudit(AuditFilter{Limit: 2, Offset: 0})
	if err != nil || total != 3 || len(limited) != 2 {
		t.Fatalf("pagination failed: total=%d len=%d err=%v", total, len(limited), err)
	}
	page2, _, _ := ListAudit(AuditFilter{Limit: 2, Offset: 2})
	if len(page2) != 1 {
		t.Fatalf("second page expected 1, got %d", len(page2))
	}
}

func TestRecordAuditTruncatesUserAgent(t *testing.T) {
	cleanup := setupAuditDB(t)
	defer cleanup()

	longUA := strings.Repeat("A", 1000)
	if _, err := RecordAudit(AuditEntry{
		Action: "post.create", UserAgent: longUA, Metadata: json.RawMessage(`{"ok":true}`),
	}); err != nil {
		t.Fatalf("RecordAudit: %v", err)
	}
	entries, _, err := ListAudit(AuditFilter{Limit: 1})
	if err != nil || len(entries) != 1 {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(entries[0].UserAgent) > 256 {
		t.Errorf("user agent not truncated: %d chars", len(entries[0].UserAgent))
	}
	if entries[0].Outcome != "success" || entries[0].ActorType != "anonymous" || entries[0].AuthMethod != "none" {
		t.Errorf("defaults not applied: %+v", entries[0])
	}
}
