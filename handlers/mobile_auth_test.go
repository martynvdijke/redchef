package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"redchef/db"
)

func postMobileExchange(code string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"code": code})
	req := httptest.NewRequest(http.MethodPost, "/api/auth/mobile/exchange", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	MobileExchange(w, req)
	return w
}

func TestSetSessionCookieUsesConfiguredTTL(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()
	t.Setenv("SESSION_TTL", "72h")

	req := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"email":"admin","password":"test1234"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	Login(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("login status %d: %s", w.Code, w.Body.String())
	}
	var sessionCookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == "session_token" {
			sessionCookie = c
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		t.Fatal("login did not set session_token cookie")
	}
	if sessionCookie.MaxAge != 72*3600 {
		t.Errorf("MaxAge = %d, want %d", sessionCookie.MaxAge, 72*3600)
	}
	if sessionCookie.Expires.Before(time.Now().Add(71*time.Hour)) || sessionCookie.Expires.After(time.Now().Add(73*time.Hour)) {
		t.Errorf("Expires = %v, want ~72h from now", sessionCookie.Expires)
	}
	session, err := db.GetUserSession(sessionCookie.Value)
	if err != nil {
		t.Fatalf("GetUserSession: %v", err)
	}
	if session.ExpiresAt.Before(time.Now().UTC().Add(71 * time.Hour)) {
		t.Errorf("DB session expiry = %v, want ~72h", session.ExpiresAt)
	}
}

func TestMobileExchangeSuccessAndSingleUse(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()

	code, err := createMobileAuthCode(1)
	if err != nil {
		t.Fatalf("createMobileAuthCode: %v", err)
	}
	if len(code) != 43 {
		t.Errorf("raw code length = %d, want 43 (32 bytes base64url)", len(code))
	}
	var storedHash string
	var usedAt any
	if err := db.DB.QueryRow("SELECT code_hash, used_at FROM mobile_auth_codes WHERE user_id = 1").Scan(&storedHash, &usedAt); err != nil {
		t.Fatalf("read stored code: %v", err)
	}
	if storedHash == code || storedHash != db.MobileAuthCodeHash(code) {
		t.Fatal("handoff code must be stored as its SHA-256 hash, not raw")
	}

	w := postMobileExchange(code)
	if w.Code != http.StatusOK {
		t.Fatalf("exchange status %d: %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	var payload struct {
		Session string `json:"session"`
	}
	if err := json.NewDecoder(w.Body).Decode(&payload); err != nil {
		t.Fatalf("decode exchange response: %v", err)
	}
	if payload.Session == "" {
		t.Fatal("exchange response missing session token")
	}
	var cookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == "session_token" {
			cookie = c
		}
	}
	if cookie == nil || cookie.Value != payload.Session {
		t.Fatalf("session_token cookie missing or mismatched: %+v", cookie)
	}
	if cookie.MaxAge != int((90 * 24 * time.Hour).Seconds()) {
		t.Errorf("cookie MaxAge = %d, want 90d", cookie.MaxAge)
	}
	if cookie.Path != "/" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("unexpected session cookie flags: %+v", cookie)
	}
	session, err := db.GetUserSession(payload.Session)
	if err != nil {
		t.Fatalf("exchange session not persisted: %v", err)
	}
	if session.UserID != 1 {
		t.Errorf("session user_id = %d, want 1", session.UserID)
	}
	var authMethod string
	if err := db.DB.QueryRow("SELECT auth_method FROM user_sessions WHERE token = ?", payload.Session).Scan(&authMethod); err != nil {
		t.Fatal(err)
	}
	if authMethod != "oidc" {
		t.Errorf("auth_method = %q, want oidc", authMethod)
	}

	// Replay must fail with JSON error.
	replay := postMobileExchange(code)
	if replay.Code != http.StatusBadRequest {
		t.Fatalf("replay status %d, want 400: %s", replay.Code, replay.Body.String())
	}
	var errBody map[string]string
	json.NewDecoder(replay.Body).Decode(&errBody)
	if errBody["error"] == "" {
		t.Errorf("replay response missing error field: %v", errBody)
	}
}

func TestMobileExchangeConcurrentSingleUse(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()

	code, err := createMobileAuthCode(1)
	if err != nil {
		t.Fatalf("createMobileAuthCode: %v", err)
	}
	const workers = 5
	var successes, failures atomic.Int32
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			switch postMobileExchange(code).Code {
			case http.StatusOK:
				successes.Add(1)
			case http.StatusBadRequest:
				failures.Add(1)
			}
		}()
	}
	wg.Wait()
	if successes.Load() != 1 || failures.Load() != workers-1 {
		t.Fatalf("concurrent exchange successes=%d failures=%d, want 1/%d", successes.Load(), failures.Load(), workers-1)
	}
}

func TestMobileExchangeRejectsInvalidExpiredAndMissingUser(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()

	// Unknown code.
	if w := postMobileExchange("not-a-real-code"); w.Code != http.StatusBadRequest {
		t.Errorf("unknown code status %d, want 400", w.Code)
	}
	// Missing/malformed request.
	req := httptest.NewRequest(http.MethodPost, "/api/auth/mobile/exchange", strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	MobileExchange(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("missing code status %d, want 400", w.Code)
	}
	// Expired code.
	expired := "expired-code"
	if err := db.CreateMobileAuthCode(1, db.MobileAuthCodeHash(expired), time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("create expired code: %v", err)
	}
	if w := postMobileExchange(expired); w.Code != http.StatusBadRequest {
		t.Errorf("expired code status %d, want 400", w.Code)
	}
	// Code for a user that no longer exists.
	orphan := "orphan-code"
	if err := db.CreateMobileAuthCode(9999, db.MobileAuthCodeHash(orphan), time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("create orphan code: %v", err)
	}
	if w := postMobileExchange(orphan); w.Code != http.StatusBadRequest {
		t.Errorf("orphan user status %d, want 400", w.Code)
	}
}
