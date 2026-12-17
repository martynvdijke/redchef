package db

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSessionTTLConfig(t *testing.T) {
	t.Setenv("SESSION_TTL", "")
	if got := SessionTTL(); got != DefaultSessionTTL {
		t.Fatalf("unset SESSION_TTL = %v, want %v", got, DefaultSessionTTL)
	}
	if DefaultSessionTTL != 90*24*time.Hour {
		t.Fatalf("DefaultSessionTTL = %v, want 2160h", DefaultSessionTTL)
	}
	for _, invalid := range []string{"abc", "0s", "-1h", "   "} {
		t.Setenv("SESSION_TTL", invalid)
		if got := SessionTTL(); got != DefaultSessionTTL {
			t.Errorf("SESSION_TTL=%q gave %v, want default", invalid, got)
		}
	}
	t.Setenv("SESSION_TTL", "48h")
	if got := SessionTTL(); got != 48*time.Hour {
		t.Errorf("SESSION_TTL=48h gave %v, want 48h", got)
	}
}

func TestUserSessionExpiryAndSliding(t *testing.T) {
	setupTestDB(t)
	defer cleanupTestDB(t)
	t.Setenv("SESSION_TTL", "1h")
	if _, err := CreateUser("session@test.com", "password123"); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	session, err := CreateUserSession(1)
	if err != nil {
		t.Fatalf("CreateUserSession: %v", err)
	}
	now := time.Now().UTC()
	if session.ExpiresAt.Before(now.Add(59*time.Minute)) || session.ExpiresAt.After(now.Add(61*time.Minute)) {
		t.Fatalf("new session ExpiresAt = %v, want ~1h from now", session.ExpiresAt)
	}
	var expiresRaw sql.NullString
	if err := DB.QueryRow("SELECT expires_at FROM user_sessions WHERE token = ?", session.Token).Scan(&expiresRaw); err != nil {
		t.Fatalf("read expires_at: %v", err)
	}
	if !expiresRaw.Valid || expiresRaw.String == "" {
		t.Fatal("new user session must persist expires_at")
	}

	// More than half the TTL remaining: lookup must not extend it.
	kept := now.Add(40 * time.Minute)
	if _, err := DB.Exec("UPDATE user_sessions SET expires_at = ? WHERE token = ?", formatSQLTime(kept), session.Token); err != nil {
		t.Fatal(err)
	}
	got, err := GetUserSession(session.Token)
	if err != nil {
		t.Fatalf("GetUserSession (unexpired): %v", err)
	}
	if diff := got.ExpiresAt.Sub(kept); diff < -time.Second || diff > time.Second {
		t.Errorf("lookup extended expiry with >half TTL left: got %v want %v", got.ExpiresAt, kept)
	}

	// Less than half the TTL remaining: lookup slides expiry to now+TTL.
	short := time.Now().UTC().Add(20 * time.Minute)
	if _, err := DB.Exec("UPDATE user_sessions SET expires_at = ? WHERE token = ?", formatSQLTime(short), session.Token); err != nil {
		t.Fatal(err)
	}
	got, err = GetUserSession(session.Token)
	if err != nil {
		t.Fatalf("GetUserSession (sliding): %v", err)
	}
	expected := time.Now().UTC().Add(time.Hour)
	if got.ExpiresAt.Before(expected.Add(-5*time.Second)) || got.ExpiresAt.After(expected.Add(5*time.Second)) {
		t.Errorf("sliding lookup expiry = %v, want ~%v", got.ExpiresAt, expected)
	}
	if err := DB.QueryRow("SELECT expires_at FROM user_sessions WHERE token = ?", session.Token).Scan(&expiresRaw); err != nil {
		t.Fatal(err)
	}
	persisted, _ := parseTime(expiresRaw.String)
	if persisted.Before(expected.Add(-5 * time.Second)) {
		t.Errorf("sliding expiry not persisted: %v", persisted)
	}

	// Expired sessions are rejected and removed.
	if _, err := DB.Exec("UPDATE user_sessions SET expires_at = ? WHERE token = ?", formatSQLTime(time.Now().UTC().Add(-time.Minute)), session.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := GetUserSession(session.Token); err == nil {
		t.Fatal("expired user session should be rejected")
	}
	var count int
	DB.QueryRow("SELECT COUNT(*) FROM user_sessions WHERE token = ?", session.Token).Scan(&count)
	if count != 0 {
		t.Errorf("expired session row should be deleted, count=%d", count)
	}
}

func TestLegacySessionExpiryAndSliding(t *testing.T) {
	setupTestDB(t)
	defer cleanupTestDB(t)
	t.Setenv("SESSION_TTL", "2h")
	if _, err := CreateUser("legacy@test.com", "password123"); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	session, err := CreateSession(1)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	now := time.Now().UTC()
	if session.ExpiresAt.Before(now.Add(119*time.Minute)) || session.ExpiresAt.After(now.Add(121*time.Minute)) {
		t.Fatalf("legacy session ExpiresAt = %v, want ~2h", session.ExpiresAt)
	}

	// Sliding: below half TTL gets extended.
	if _, err := DB.Exec("UPDATE sessions SET expires_at = ? WHERE token = ?", formatSQLTime(now.Add(30*time.Minute)), session.Token); err != nil {
		t.Fatal(err)
	}
	got, err := GetSession(session.Token)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.ExpiresAt.Before(time.Now().UTC().Add(115 * time.Minute)) {
		t.Errorf("legacy session not slid: %v", got.ExpiresAt)
	}

	// Expired legacy session rejected.
	if _, err := DB.Exec("UPDATE sessions SET expires_at = ? WHERE token = ?", formatSQLTime(time.Now().UTC().Add(-time.Minute)), session.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := GetSession(session.Token); err == nil {
		t.Fatal("expired legacy session should be rejected")
	}
}

func TestMigrationBackfillsExpiresAtForExistingSessions(t *testing.T) {
	cleanupTestDB(t)
	path := filepath.Join(t.TempDir(), "old.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open old db: %v", err)
	}
	_, err = old.Exec(`
		CREATE TABLE users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			username TEXT UNIQUE NOT NULL,
			password_hash TEXT NOT NULL,
			email TEXT DEFAULT '',
			role TEXT DEFAULT 'normal',
			paid INTEGER DEFAULT 0,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);
		CREATE TABLE user_sessions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			token TEXT UNIQUE NOT NULL,
			user_id INTEGER NOT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);
		INSERT INTO users (username, password_hash, email, role, paid) VALUES ('old', 'x', 'old@example.com', 'normal', 0);
		INSERT INTO user_sessions (token, user_id, created_at) VALUES ('legacy-token', 1, datetime('now', '-200 days'));
	`)
	if err != nil {
		old.Close()
		t.Fatalf("seed old schema: %v", err)
	}
	old.Close()

	t.Setenv("SESSION_TTL", "24h")
	if err := Init(path); err != nil {
		t.Fatalf("Init migrated db: %v", err)
	}
	defer cleanupTestDB(t)

	// The pre-existing session keeps working and got a fresh expires_at.
	got, err := GetUserSession("legacy-token")
	if err != nil {
		t.Fatalf("GetUserSession existing token: %v", err)
	}
	if got.ExpiresAt.Before(time.Now().UTC().Add(23 * time.Hour)) {
		t.Errorf("existing session expiry = %v, want fresh 24h TTL", got.ExpiresAt)
	}

	// Also check the legacy sessions table gets the column/backfill when absent.
	old2, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old2.Exec("INSERT INTO sessions (token, user_id, expires_at) VALUES ('legacy-admin', 1, NULL)"); err == nil {
		// A NULL expiry defensively falls back to now+TTL on lookup.
		if gotAdmin, err := GetSession("legacy-admin"); err != nil {
			t.Fatalf("GetSession null expiry: %v", err)
		} else if gotAdmin.ExpiresAt.Before(time.Now().UTC().Add(23 * time.Hour)) {
			t.Errorf("null-expiry legacy session = %v, want fresh TTL", gotAdmin.ExpiresAt)
		}
	}
	old2.Close()
	os.Remove(path)
}
