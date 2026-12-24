package handlers

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"redchef/db"
)

type deviceStartResponse struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

type deviceErrorResponse struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

type devicePollResponse struct {
	Session    string `json:"session"`
	Token      string `json:"token"`
	TokenType  string `json:"token_type"`
	CookieName string `json:"cookie_name"`
	ExpiresIn  int    `json:"expires_in"`
	User       struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		Username string `json:"username"`
		Email    string `json:"email"`
		Role     string `json:"role"`
	} `json:"user"`
}

func testStartPairing(t *testing.T, ip, body string) (*httptest.ResponseRecorder, deviceStartResponse) {
	t.Helper()
	if body == "" {
		body = "{}"
	}
	req := httptest.NewRequest(http.MethodPost, "http://redchef.example/auth/device/start", strings.NewReader(body))
	req.RemoteAddr = ip + ":12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "RedChefTest/1.0")
	w := httptest.NewRecorder()
	DeviceStart(w, req)
	var out deviceStartResponse
	if w.Code == http.StatusOK {
		if err := json.NewDecoder(w.Body).Decode(&out); err != nil {
			t.Fatalf("decode start response: %v (%s)", err, w.Body.String())
		}
	}
	return w, out
}

func testPoll(t *testing.T, ip, deviceCode string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{"device_code": deviceCode})
	req := httptest.NewRequest(http.MethodPost, "http://redchef.example/auth/device/poll", strings.NewReader(string(payload)))
	req.RemoteAddr = ip + ":12345"
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	DevicePoll(w, req)
	var out map[string]any
	_ = json.NewDecoder(w.Body).Decode(&out)
	return w, out
}

func testPollOK(t *testing.T, ip, deviceCode string) (*httptest.ResponseRecorder, devicePollResponse) {
	t.Helper()
	payload, _ := json.Marshal(map[string]string{"device_code": deviceCode})
	req := httptest.NewRequest(http.MethodPost, "http://redchef.example/auth/device/poll", strings.NewReader(string(payload)))
	req.RemoteAddr = ip + ":12345"
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	DevicePoll(w, req)
	var out devicePollResponse
	if w.Code == http.StatusOK {
		if err := json.NewDecoder(w.Body).Decode(&out); err != nil {
			t.Fatalf("decode poll response: %v (%s)", err, w.Body.String())
		}
	}
	return w, out
}

func serveDeviceWithAuth(h http.HandlerFunc, method, target string, form url.Values, sessionToken, ip string) *httptest.ResponseRecorder {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, "http://redchef.example"+target, body)
	req.RemoteAddr = ip + ":12345"
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if sessionToken != "" {
		req.AddCookie(&http.Cookie{Name: "session_token", Value: sessionToken})
	}
	w := httptest.NewRecorder()
	AuthMiddleware(h).ServeHTTP(w, req)
	return w
}

func adminUser(t *testing.T) *db.User {
	t.Helper()
	user, err := db.GetUserByUsername("admin")
	if err != nil {
		user, err = db.GetUserByEmail("admin")
	}
	if err != nil {
		t.Fatalf("get admin user: %v", err)
	}
	full, err := db.GetUserByID(user.ID)
	if err != nil {
		t.Fatalf("reload admin user: %v", err)
	}
	return full
}

func TestDevicePairingStartPendingApprovePollSuccess(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()
	resetDevicePairingLimits()
	defer resetDevicePairingLimits()

	ip := "203.0.113.10"
	startRec, start := testStartPairing(t, ip, `{"device_name":"Living Room TV"}`)
	if startRec.Code != http.StatusOK {
		t.Fatalf("start status = %d: %s", startRec.Code, startRec.Body.String())
	}
	if got := startRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("start Cache-Control = %q, want no-store", got)
	}
	if len(start.DeviceCode) != 43 {
		t.Errorf("device_code length = %d, want 43", len(start.DeviceCode))
	}
	if len(start.UserCode) != 6 {
		t.Errorf("user_code length = %d, want 6: %q", len(start.UserCode), start.UserCode)
	}
	for _, r := range start.UserCode {
		if !strings.ContainsRune(db.DeviceUserCodeAlphabet, r) {
			t.Errorf("user_code %q contains char %q outside alphabet", start.UserCode, r)
		}
	}
	if start.VerificationURI != "http://redchef.example/auth/device" {
		t.Errorf("verification_uri = %q", start.VerificationURI)
	}
	if start.VerificationURIComplete != start.VerificationURI+"?code="+start.UserCode {
		t.Errorf("verification_uri_complete = %q", start.VerificationURIComplete)
	}
	if start.ExpiresIn != 600 || start.Interval != 2 {
		t.Errorf("expires_in/interval = %d/%d, want 600/2", start.ExpiresIn, start.Interval)
	}

	// Only hashes may be persisted, never the raw codes.
	var storedDeviceHash, storedUserHash, storedName, storedIP string
	if err := db.DB.QueryRow(
		`SELECT device_code_hash, user_code_hash, device_name, ip FROM device_authorizations`,
	).Scan(&storedDeviceHash, &storedUserHash, &storedName, &storedIP); err != nil {
		t.Fatalf("read stored device authorization: %v", err)
	}
	if storedDeviceHash == start.DeviceCode || storedDeviceHash != db.DeviceCodeHash(start.DeviceCode) {
		t.Error("device code must be stored hashed")
	}
	if storedUserHash == start.UserCode || storedUserHash != db.DeviceUserCodeHash(start.UserCode) {
		t.Error("user code must be stored hashed")
	}
	if storedName != "Living Room TV" {
		t.Errorf("device_name = %q, want Living Room TV", storedName)
	}
	if storedIP != ip {
		t.Errorf("ip = %q, want %q", storedIP, ip)
	}

	// Pending poll.
	pendingRec, pending := testPoll(t, ip, start.DeviceCode)
	if pendingRec.Code != http.StatusBadRequest {
		t.Fatalf("pending poll status = %d, want 400: %s", pendingRec.Code, pendingRec.Body.String())
	}
	if pending["error"] != "authorization_pending" {
		t.Errorf("pending error = %v, want authorization_pending", pending["error"])
	}
	if got := pendingRec.Header().Get("Retry-After"); got != "2" {
		t.Errorf("pending Retry-After = %q, want 2", got)
	}
	if got := pendingRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("poll Cache-Control = %q, want no-store", got)
	}

	// The browser approval page requires a real signed-in session.
	admin := adminUser(t)
	browserSession, err := db.CreateUserSession(admin.ID)
	if err != nil {
		t.Fatalf("create browser session: %v", err)
	}
	pageRec := serveDeviceWithAuth(DeviceApprovalPage, http.MethodGet, "/auth/device?code="+start.UserCode, nil, browserSession.Token, "198.51.100.7")
	if pageRec.Code != http.StatusOK {
		t.Fatalf("approval page status = %d: %s", pageRec.Code, pageRec.Body.String())
	}
	pageHTML := pageRec.Body.String()
	grouped := start.UserCode[:3] + "-" + start.UserCode[3:]
	for _, want := range []string{grouped, "Living Room TV", ip, `action="/auth/device/approve"`, `action="/auth/device/deny"`, `name="code"`, `maxlength="9"`, `placeholder="ABC123"`, `name="csrf_token"`} {
		if !strings.Contains(pageHTML, want) {
			t.Errorf("approval page missing %q", want)
		}
	}
	expectedCSRF := deviceCSRFToken(browserSession.Token)
	if !strings.Contains(pageHTML, `value="`+expectedCSRF+`"`) {
		t.Errorf("approval page missing CSRF token bound to session")
	}

	// Approve with a lower-case, dashed code to exercise normalization.
	approveRec := serveDeviceWithAuth(DeviceApprove, http.MethodPost, "/auth/device/approve", url.Values{
		"code":       {strings.ToLower(grouped)},
		"csrf_token": {expectedCSRF},
	}, browserSession.Token, "198.51.100.7")
	if approveRec.Code != http.StatusSeeOther {
		t.Fatalf("approve status = %d, want 303: %s", approveRec.Code, approveRec.Body.String())
	}
	location := approveRec.Header().Get("Location")
	if !strings.Contains(location, "/auth/device?code="+start.UserCode) || !strings.Contains(location, "status=approved") {
		t.Errorf("approve redirect = %q", location)
	}

	// Poll success returns a normal session and consumes the request.
	pollRec, poll := testPollOK(t, ip, start.DeviceCode)
	if pollRec.Code != http.StatusOK {
		t.Fatalf("approved poll status = %d: %s", pollRec.Code, pollRec.Body.String())
	}
	if poll.Token == "" || poll.Session != poll.Token {
		t.Fatalf("poll token/session missing or mismatched: %+v", poll)
	}
	if poll.TokenType != "Cookie" || poll.CookieName != "session_token" {
		t.Errorf("token_type/cookie_name = %q/%q", poll.TokenType, poll.CookieName)
	}
	if poll.ExpiresIn != int(db.SessionTTL().Seconds()) {
		t.Errorf("expires_in = %d, want %d", poll.ExpiresIn, int(db.SessionTTL().Seconds()))
	}
	if poll.User.ID != admin.ID || poll.User.Email != admin.Email || poll.User.Role != admin.Role || poll.User.Username != admin.Username {
		t.Errorf("poll user = %+v, want admin %d/%s/%s", poll.User, admin.ID, admin.Email, admin.Role)
	}
	if got := pollRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("approved poll Cache-Control = %q", got)
	}
	var pollCookie *http.Cookie
	for _, c := range pollRec.Result().Cookies() {
		if c.Name == "session_token" {
			pollCookie = c
		}
	}
	if pollCookie == nil || pollCookie.Value != poll.Token {
		t.Fatalf("device poll did not set matching session_token cookie: %+v", pollCookie)
	}

	// The session is a real session accepted by the existing auth middleware.
	session, err := db.GetUserSession(poll.Token)
	if err != nil {
		t.Fatalf("session from device poll not usable: %v", err)
	}
	if session.UserID != admin.ID {
		t.Errorf("session user_id = %d, want %d", session.UserID, admin.ID)
	}
	var authMethod string
	if err := db.DB.QueryRow("SELECT auth_method FROM user_sessions WHERE token = ?", poll.Token).Scan(&authMethod); err != nil {
		t.Fatal(err)
	}
	if authMethod != "device" {
		t.Errorf("auth_method = %q, want device", authMethod)
	}
	meReq := httptest.NewRequest(http.MethodGet, "http://redchef.example/api/auth/me", nil)
	meReq.AddCookie(&http.Cookie{Name: "session_token", Value: poll.Token})
	meRec := httptest.NewRecorder()
	AuthMiddleware(http.HandlerFunc(Me)).ServeHTTP(meRec, meReq)
	var me struct {
		Authenticated bool   `json:"authenticated"`
		Email         string `json:"email"`
	}
	if err := json.NewDecoder(meRec.Body).Decode(&me); err != nil {
		t.Fatalf("decode /me: %v", err)
	}
	if !me.Authenticated || me.Email != admin.Email {
		t.Errorf("/me with device session = %+v", me)
	}

	// Replay and unknown codes are invalid_grant.
	replayRec, replay := testPoll(t, ip, start.DeviceCode)
	if replayRec.Code != http.StatusBadRequest || replay["error"] != "invalid_grant" {
		t.Errorf("replay = %d %v, want 400 invalid_grant", replayRec.Code, replay["error"])
	}
	unknownRec, unknown := testPoll(t, ip, "definitely-not-a-real-device-code")
	if unknownRec.Code != http.StatusBadRequest || unknown["error"] != "invalid_grant" {
		t.Errorf("unknown poll = %d %v, want 400 invalid_grant", unknownRec.Code, unknown["error"])
	}
}

func TestDevicePairingSlowDownAndPendingResume(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()
	resetDevicePairingLimits()
	defer resetDevicePairingLimits()

	ip := "203.0.113.11"
	startRec, start := testStartPairing(t, ip, "")
	if startRec.Code != http.StatusOK {
		t.Fatalf("start status = %d", startRec.Code)
	}
	// First poll is allowed and reports pending.
	rec1, body1 := testPoll(t, ip, start.DeviceCode)
	if rec1.Code != http.StatusBadRequest || body1["error"] != "authorization_pending" {
		t.Fatalf("first poll = %d %v", rec1.Code, body1["error"])
	}
	// Immediate second poll is too fast.
	rec2, body2 := testPoll(t, ip, start.DeviceCode)
	if rec2.Code != http.StatusBadRequest || body2["error"] != "slow_down" {
		t.Fatalf("second poll = %d %v, want slow_down", rec2.Code, body2["error"])
	}
	if got := rec2.Header().Get("Retry-After"); got != "5" {
		t.Errorf("slow_down Retry-After = %q, want 5", got)
	}
	// After the interval has passed, pending polling works again.
	devicePollMu.Lock()
	deviceLastPoll[db.DeviceCodeHash(start.DeviceCode)] = time.Now().Add(-3 * time.Second)
	devicePollMu.Unlock()
	rec3, body3 := testPoll(t, ip, start.DeviceCode)
	if rec3.Code != http.StatusBadRequest || body3["error"] != "authorization_pending" {
		t.Fatalf("poll after interval = %d %v, want authorization_pending", rec3.Code, body3["error"])
	}
}

func TestDevicePairingDeny(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()
	resetDevicePairingLimits()
	defer resetDevicePairingLimits()

	ip := "203.0.113.12"
	_, start := testStartPairing(t, ip, `{"device_name":"Kitchen Tablet"}`)
	admin := adminUser(t)
	browserSession, err := db.CreateUserSession(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	csrf := deviceCSRFToken(browserSession.Token)

	denyRec := serveDeviceWithAuth(DeviceDeny, http.MethodPost, "/auth/device/deny", url.Values{
		"code":       {start.UserCode},
		"csrf_token": {csrf},
	}, browserSession.Token, "198.51.100.8")
	if denyRec.Code != http.StatusSeeOther {
		t.Fatalf("deny status = %d, want 303: %s", denyRec.Code, denyRec.Body.String())
	}
	if loc := denyRec.Header().Get("Location"); !strings.Contains(loc, "status=denied") {
		t.Errorf("deny redirect = %q", loc)
	}

	pollRec, poll := testPoll(t, ip, start.DeviceCode)
	if pollRec.Code != http.StatusBadRequest || poll["error"] != "access_denied" {
		t.Fatalf("denied poll = %d %v, want access_denied", pollRec.Code, poll["error"])
	}

	// The page reflects the denied state and can no longer be approved.
	pageRec := serveDeviceWithAuth(DeviceApprovalPage, http.MethodGet, "/auth/device?code="+start.UserCode, nil, browserSession.Token, "198.51.100.8")
	if pageRec.Code != http.StatusOK || !strings.Contains(pageRec.Body.String(), "Sign-in denied") {
		t.Errorf("denied page = %d, body should show denied", pageRec.Code)
	}
	approveRec := serveDeviceWithAuth(DeviceApprove, http.MethodPost, "/auth/device/approve", url.Values{
		"code":       {start.UserCode},
		"csrf_token": {csrf},
	}, browserSession.Token, "198.51.100.8")
	if approveRec.Code != http.StatusBadRequest {
		t.Errorf("approve after deny status = %d, want 400", approveRec.Code)
	}
}

func TestDevicePairingExpired(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()
	resetDevicePairingLimits()
	defer resetDevicePairingLimits()

	ip := "203.0.113.13"
	_, start := testStartPairing(t, ip, "")
	past := time.Now().UTC().Add(-time.Minute).Format("2006-01-02 15:04:05")
	if _, err := db.DB.Exec("UPDATE device_authorizations SET expires_at = ?, created_at = ?", past, past); err != nil {
		t.Fatalf("expire row: %v", err)
	}

	pollRec, poll := testPoll(t, ip, start.DeviceCode)
	if pollRec.Code != http.StatusBadRequest || poll["error"] != "expired_token" {
		t.Fatalf("expired poll = %d %v, want 400 expired_token", pollRec.Code, poll["error"])
	}

	admin := adminUser(t)
	browserSession, err := db.CreateUserSession(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	pageRec := serveDeviceWithAuth(DeviceApprovalPage, http.MethodGet, "/auth/device?code="+start.UserCode, nil, browserSession.Token, "198.51.100.9")
	if pageRec.Code != http.StatusBadRequest || !strings.Contains(pageRec.Body.String(), "expired") {
		t.Errorf("expired page = %d", pageRec.Code)
	}
	approveRec := serveDeviceWithAuth(DeviceApprove, http.MethodPost, "/auth/device/approve", url.Values{
		"code":       {start.UserCode},
		"csrf_token": {deviceCSRFToken(browserSession.Token)},
	}, browserSession.Token, "198.51.100.9")
	if approveRec.Code != http.StatusBadRequest {
		t.Errorf("approve expired status = %d, want 400", approveRec.Code)
	}
}

func TestDevicePairingAuthRequiredAndCSRF(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()
	resetDevicePairingLimits()
	defer resetDevicePairingLimits()

	ip := "203.0.113.14"
	_, start := testStartPairing(t, ip, "")
	admin := adminUser(t)
	adminSession, err := db.CreateUserSession(admin.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Page without session redirects to login with a next target.
	req := httptest.NewRequest(http.MethodGet, "http://redchef.example/auth/device?code="+start.UserCode, nil)
	req.RemoteAddr = ip + ":12345"
	rec := httptest.NewRecorder()
	AuthMiddleware(http.HandlerFunc(DeviceApprovalPage)).ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("unauthenticated page status = %d, want 303", rec.Code)
	}
	wantNext := "/?next=" + url.QueryEscape("/auth/device?code="+start.UserCode)
	if loc := rec.Header().Get("Location"); loc != wantNext {
		t.Errorf("unauthenticated page redirect = %q, want %q", loc, wantNext)
	}

	// Approve/deny without a session are rejected.
	if r := serveDeviceWithAuth(DeviceApprove, http.MethodPost, "/auth/device/approve", url.Values{"code": {start.UserCode}}, "", ip); r.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated approve = %d, want 401", r.Code)
	}
	if r := serveDeviceWithAuth(DeviceDeny, http.MethodPost, "/auth/device/deny", url.Values{"code": {start.UserCode}}, "", ip); r.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated deny = %d, want 401", r.Code)
	}

	// Missing or wrong CSRF is rejected before changing anything.
	if r := serveDeviceWithAuth(DeviceApprove, http.MethodPost, "/auth/device/approve", url.Values{
		"code": {start.UserCode},
	}, adminSession.Token, ip); r.Code != http.StatusForbidden {
		t.Errorf("missing csrf approve = %d, want 403", r.Code)
	}
	if r := serveDeviceWithAuth(DeviceApprove, http.MethodPost, "/auth/device/approve", url.Values{
		"code":       {start.UserCode},
		"csrf_token": {"not-the-right-token"},
	}, adminSession.Token, ip); r.Code != http.StatusForbidden {
		t.Errorf("wrong csrf approve = %d, want 403", r.Code)
	}

	// A CSRF token minted for one session does not work with another session.
	otherID, err := db.CreateUser("other@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	otherSession, err := db.CreateUserSession(otherID)
	if err != nil {
		t.Fatal(err)
	}
	if r := serveDeviceWithAuth(DeviceApprove, http.MethodPost, "/auth/device/approve", url.Values{
		"code":       {start.UserCode},
		"csrf_token": {deviceCSRFToken(adminSession.Token)},
	}, otherSession.Token, ip); r.Code != http.StatusForbidden {
		t.Errorf("cross-session csrf approve = %d, want 403", r.Code)
	}

	// The request is still pending after all those rejected attempts.
	pollRec, poll := testPoll(t, ip, start.DeviceCode)
	if pollRec.Code != http.StatusBadRequest || poll["error"] != "authorization_pending" {
		t.Fatalf("poll after rejected attempts = %d %v, want pending", pollRec.Code, poll["error"])
	}

	// Invalid code with valid CSRF renders an error without approving.
	invalidRec := serveDeviceWithAuth(DeviceApprove, http.MethodPost, "/auth/device/approve", url.Values{
		"code":       {"BAD1!!"},
		"csrf_token": {deviceCSRFToken(adminSession.Token)},
	}, adminSession.Token, ip)
	if invalidRec.Code != http.StatusBadRequest {
		t.Errorf("invalid code approve = %d, want 400", invalidRec.Code)
	}

	// An already-approved request cannot be taken over by a different account.
	approveRec := serveDeviceWithAuth(DeviceApprove, http.MethodPost, "/auth/device/approve", url.Values{
		"code":       {start.UserCode},
		"csrf_token": {deviceCSRFToken(adminSession.Token)},
	}, adminSession.Token, ip)
	if approveRec.Code != http.StatusSeeOther {
		t.Fatalf("admin approve status = %d: %s", approveRec.Code, approveRec.Body.String())
	}
	// Repeating the approval by the same account is idempotent.
	repeatApprove := serveDeviceWithAuth(DeviceApprove, http.MethodPost, "/auth/device/approve", url.Values{
		"code":       {start.UserCode},
		"csrf_token": {deviceCSRFToken(adminSession.Token)},
	}, adminSession.Token, ip)
	if repeatApprove.Code != http.StatusSeeOther {
		t.Errorf("repeat approve by same user status = %d, want 303", repeatApprove.Code)
	}
	otherApprove := serveDeviceWithAuth(DeviceApprove, http.MethodPost, "/auth/device/approve", url.Values{
		"code":       {start.UserCode},
		"csrf_token": {deviceCSRFToken(otherSession.Token)},
	}, otherSession.Token, ip)
	if otherApprove.Code != http.StatusBadRequest {
		t.Errorf("second account approve status = %d, want 400", otherApprove.Code)
	}
	_, pollOK := testPollOK(t, ip, start.DeviceCode)
	if pollOK.User.ID != admin.ID {
		t.Errorf("device bound to user %d, want admin %d", pollOK.User.ID, admin.ID)
	}
}

func TestDevicePairingPageManualEntryAndBadCodes(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()
	resetDevicePairingLimits()
	defer resetDevicePairingLimits()

	admin := adminUser(t)
	browserSession, err := db.CreateUserSession(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	pageRec := serveDeviceWithAuth(DeviceApprovalPage, http.MethodGet, "/auth/device", nil, browserSession.Token, "198.51.100.10")
	if pageRec.Code != http.StatusOK {
		t.Fatalf("manual entry page status = %d", pageRec.Code)
	}
	html := pageRec.Body.String()
	for _, want := range []string{`name="code"`, `maxlength="9"`, `autocomplete="off"`, `placeholder="ABC123"`, `action="/auth/device/approve"`, `action="/auth/device/deny"`} {
		if !strings.Contains(html, want) {
			t.Errorf("manual entry page missing %q", want)
		}
	}

	// Malformed and unknown codes show an invalid state.
	for _, code := range []string{"ABC1", "ABCDE", "ABC123", "ZZZZZZ"} {
		rec := serveDeviceWithAuth(DeviceApprovalPage, http.MethodGet, "/auth/device?code="+url.QueryEscape(code), nil, browserSession.Token, "198.51.100.10")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Invalid code") {
			t.Errorf("code %q page = %d, want 400 invalid", code, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `action="/auth/device/approve"`) {
			t.Errorf("invalid code page should still offer manual entry forms")
		}
	}

	// Poll request validation.
	badPayload := httptest.NewRequest(http.MethodPost, "http://redchef.example/auth/device/poll", strings.NewReader(`{}`))
	badPayload.RemoteAddr = "203.0.113.15:12345"
	badPayload.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	DevicePoll(w, badPayload)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_request") {
		t.Errorf("missing device_code poll = %d %s", w.Code, w.Body.String())
	}
	badJSON := httptest.NewRequest(http.MethodPost, "http://redchef.example/auth/device/start", strings.NewReader(`not json`))
	badJSON.RemoteAddr = "203.0.113.16:12345"
	w = httptest.NewRecorder()
	DeviceStart(w, badJSON)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_request") {
		t.Errorf("bad start JSON = %d %s", w.Code, w.Body.String())
	}
}

func TestDevicePairingDeletedApproverFailsSafely(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()
	resetDevicePairingLimits()
	defer resetDevicePairingLimits()

	ip := "203.0.113.17"
	_, start := testStartPairing(t, ip, "")
	bobID, err := db.CreateUser("bob@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	bobSession, err := db.CreateUserSession(bobID)
	if err != nil {
		t.Fatal(err)
	}
	approveRec := serveDeviceWithAuth(DeviceApprove, http.MethodPost, "/auth/device/approve", url.Values{
		"code":       {start.UserCode},
		"csrf_token": {deviceCSRFToken(bobSession.Token)},
	}, bobSession.Token, ip)
	if approveRec.Code != http.StatusSeeOther {
		t.Fatalf("bob approve status = %d: %s", approveRec.Code, approveRec.Body.String())
	}
	// Delete only the user row so the approved request still points at a user
	// that no longer exists.
	if _, err := db.DB.Exec("DELETE FROM users WHERE id = ?", bobID); err != nil {
		t.Fatalf("delete bob: %v", err)
	}
	pollRec, poll := testPoll(t, ip, start.DeviceCode)
	if pollRec.Code != http.StatusBadRequest || poll["error"] != "invalid_grant" {
		t.Errorf("poll after approver deleted = %d %v, want 400 invalid_grant", pollRec.Code, poll["error"])
	}
}

func TestDevicePairingRateLimits(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()
	resetDevicePairingLimits()
	defer resetDevicePairingLimits()

	// Start: burst of 5 per minute per IP.
	ip := "203.0.113.20"
	for i := 0; i < 5; i++ {
		if rec, _ := testStartPairing(t, ip, ""); rec.Code != http.StatusOK {
			t.Fatalf("start %d status = %d, want 200", i+1, rec.Code)
		}
	}
	if rec, _ := testStartPairing(t, ip, ""); rec.Code != http.StatusTooManyRequests {
		t.Errorf("6th start status = %d, want 429", rec.Code)
	}

	// Failed approvals: 10 per user+IP per 15 minutes.
	admin := adminUser(t)
	browserSession, err := db.CreateUserSession(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	csrf := deviceCSRFToken(browserSession.Token)
	approveIP := "203.0.113.21"
	for i := 0; i < 10; i++ {
		rec := serveDeviceWithAuth(DeviceApprove, http.MethodPost, "/auth/device/approve", url.Values{
			"code":       {fmt.Sprintf("ZZZZZ%d", i%10)},
			"csrf_token": {csrf},
		}, browserSession.Token, approveIP)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("failed approval %d status = %d, want 400", i+1, rec.Code)
		}
	}
	blocked := serveDeviceWithAuth(DeviceApprove, http.MethodPost, "/auth/device/approve", url.Values{
		"code":       {"ZZZZZZ"},
		"csrf_token": {csrf},
	}, browserSession.Token, approveIP)
	if blocked.Code != http.StatusTooManyRequests {
		t.Errorf("11th failed approval status = %d, want 429", blocked.Code)
	}

	// Poll: 60 per minute per IP.
	pollIP := "203.0.113.22"
	for i := 0; i < 60; i++ {
		rec, _ := testPoll(t, pollIP, "unknown-code")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("poll %d status = %d, want 400", i+1, rec.Code)
		}
	}
	if rec, body := testPoll(t, pollIP, "unknown-code"); rec.Code != http.StatusTooManyRequests || body["error"] != "rate_limited" {
		t.Errorf("61st poll = %d %v, want 429 rate_limited", rec.Code, body["error"])
	}
}

func TestDeviceUserCodeNormalizationAndAlphabet(t *testing.T) {
	if len(db.DeviceUserCodeAlphabet) != 32 {
		t.Fatalf("alphabet length = %d, want 32", len(db.DeviceUserCodeAlphabet))
	}
	for _, banned := range []rune{'I', 'O', '0', '1'} {
		if strings.ContainsRune(db.DeviceUserCodeAlphabet, banned) {
			t.Errorf("alphabet must exclude %q", banned)
		}
	}
	valid := map[string]string{
		"K7M4QX":   "K7M4QX",
		"k7m-4qx":  "K7M4QX",
		"k7m 4qx":  "K7M4QX",
		" k7m_4qx": "K7M4QX",
		"K7M-4QX":  "K7M4QX",
	}
	for input, want := range valid {
		got, ok := db.NormalizeDeviceUserCode(input)
		if !ok || got != want {
			t.Errorf("NormalizeDeviceUserCode(%q) = %q, %v; want %q, true", input, got, ok, want)
		}
	}
	invalid := []string{"", "K7M4Q", "K7M4QXX", "ABC123", "K7M4Q0", "K7M4QO", "K7M4QI", "K7M4Q1", "!!!!!!"}
	for _, input := range invalid {
		if got, ok := db.NormalizeDeviceUserCode(input); ok {
			t.Errorf("NormalizeDeviceUserCode(%q) = %q, true; want invalid", input, got)
		}
	}
}
