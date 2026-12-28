package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"redchef/db"
)

func findAudit(t *testing.T, f db.AuditFilter) []db.AuditEntry {
	t.Helper()
	entries, _, err := db.ListAudit(f)
	if err != nil {
		t.Fatalf("ListAudit(%+v): %v", f, err)
	}
	return entries
}

func auditRowJSON(e db.AuditEntry) string {
	b, _ := json.Marshal(e)
	return string(b)
}

func TestAuditLoginSuccessAndFailure(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()

	// Successful login.
	req := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"email":"admin","password":"test1234"}`))
	req.RemoteAddr = "203.0.113.20:4321"
	req.Header.Set("User-Agent", "AuditLoginTest/1.0")
	resp := httptest.NewRecorder()
	Login(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("login expected 200, got %d: %s", resp.Code, resp.Body.String())
	}

	rows := findAudit(t, db.AuditFilter{Action: "auth.login.success"})
	if len(rows) != 1 {
		t.Fatalf("expected 1 login success audit row, got %d", len(rows))
	}
	r := rows[0]
	if r.ActorUsername != "admin" || r.ActorRole != "admin" || r.ActorType != "admin" {
		t.Errorf("unexpected actor snapshot: %+v", r)
	}
	if r.IP != "203.0.113.20" {
		t.Errorf("expected ip 203.0.113.20, got %q", r.IP)
	}
	if r.AuthMethod != "password" || r.Outcome != "success" || r.HTTPStatus != http.StatusOK {
		t.Errorf("unexpected auth/outcome fields: %+v", r)
	}
	if r.EntityType != "user" || r.EntityID != "1" {
		t.Errorf("unexpected entity: %s #%s", r.EntityType, r.EntityID)
	}
	if r.UserAgent != "AuditLoginTest/1.0" {
		t.Errorf("user agent not captured: %q", r.UserAgent)
	}
	if strings.Contains(auditRowJSON(r), "test1234") {
		t.Fatal("password leaked into audit row")
	}

	// Wrong password, with a different client IP.
	req2 := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"email":"admin","password":"wrong-secret-pw"}`))
	req2.RemoteAddr = "198.51.100.33:9999"
	resp2 := httptest.NewRecorder()
	Login(resp2, req2)
	if resp2.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp2.Code)
	}
	failures := findAudit(t, db.AuditFilter{Action: "auth.login.failure"})
	if len(failures) != 1 {
		t.Fatalf("expected 1 login failure audit row, got %d", len(failures))
	}
	f := failures[0]
	if f.Outcome != "failure" || f.ActorUsername != "admin" || f.IP != "198.51.100.33" || f.HTTPStatus != http.StatusUnauthorized {
		t.Errorf("unexpected failure row: %+v", f)
	}
	if strings.Contains(auditRowJSON(f), "wrong-secret-pw") || strings.Contains(auditRowJSON(f), "test1234") {
		t.Fatal("password leaked into failed-login audit row")
	}
	if strings.Contains(strings.ToLower(string(f.Metadata)), "wrong-secret-pw") {
		t.Fatalf("unexpected metadata: %s", f.Metadata)
	}

	// Logout records the actor, resolved before the session is deleted.
	req3 := authenticatedRequest(t, "POST", "/api/auth/logout", nil)
	req3.RemoteAddr = "203.0.113.21:1111"
	resp3 := httptest.NewRecorder()
	Logout(resp3, req3)
	if resp3.Code != http.StatusOK {
		t.Fatalf("logout expected 200, got %d", resp3.Code)
	}
	logouts := findAudit(t, db.AuditFilter{Action: "auth.logout"})
	if len(logouts) != 1 || logouts[0].ActorUsername != "admin" || logouts[0].EntityID != "1" {
		t.Errorf("unexpected logout audit rows: %+v", logouts)
	}
}

func TestAuditPostCreateUpdateDelete(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()

	imgData := createTestImage(t)
	req := buildUploadRequest(t, "Audit Soup", "desc", "true", imgData, "audit.jpg")
	req.RemoteAddr = "203.0.113.50:5000"
	req.Header.Set("User-Agent", "AuditUploadTest/1.0")
	resp := httptest.NewRecorder()
	AdminUpload(resp, req)
	if resp.Code != http.StatusCreated {
		t.Fatalf("upload expected 201, got %d: %s", resp.Code, resp.Body.String())
	}
	var uploaded uploadResponse
	json.NewDecoder(resp.Body).Decode(&uploaded)

	rows := findAudit(t, db.AuditFilter{Action: "post.create"})
	if len(rows) != 1 {
		t.Fatalf("expected 1 post.create row, got %d", len(rows))
	}
	r := rows[0]
	if r.ActorUsername != "admin" || r.ActorRole != "admin" || r.ActorID != "1" {
		t.Errorf("unexpected actor: %+v", r)
	}
	if r.IP != "203.0.113.50" {
		t.Errorf("expected ip 203.0.113.50, got %q", r.IP)
	}
	if r.EntityType != "post" || r.EntityID != strconv.FormatInt(uploaded.ID, 10) {
		t.Errorf("unexpected entity: %s #%s", r.EntityType, r.EntityID)
	}
	if !strings.Contains(r.Summary, "Audit Soup") || !strings.Contains(r.Summary, "admin") {
		t.Errorf("summary should name actor and post: %q", r.Summary)
	}
	var meta map[string]any
	if err := json.Unmarshal(r.Metadata, &meta); err != nil {
		t.Fatalf("metadata not JSON: %v (%s)", err, r.Metadata)
	}
	if meta["title"] != "Audit Soup" || meta["media_type"] != "photo" {
		t.Errorf("unexpected metadata: %+v", meta)
	}

	// Update post.
	req2 := authenticatedRequest(t, "PATCH", "/api/admin/posts/"+strconv.FormatInt(uploaded.ID, 10), strings.NewReader(`{"title":"Audit Soup v2","tags":["soup"]}`))
	req2.SetPathValue("id", strconv.FormatInt(uploaded.ID, 10))
	req2.RemoteAddr = "203.0.113.51:5001"
	resp2 := httptest.NewRecorder()
	AdminUpdatePost(resp2, req2)
	if resp2.Code != http.StatusOK {
		t.Fatalf("update expected 200, got %d: %s", resp2.Code, resp2.Body.String())
	}
	updates := findAudit(t, db.AuditFilter{Action: "post.update", EntityType: "post", EntityID: strconv.FormatInt(uploaded.ID, 10)})
	if len(updates) != 1 {
		t.Fatalf("expected 1 post.update row, got %d", len(updates))
	}
	if !strings.Contains(string(updates[0].Metadata), "title") || updates[0].IP != "203.0.113.51" {
		t.Errorf("unexpected update audit row: %+v (%s)", updates[0], updates[0].Metadata)
	}

	// Delete post.
	req3 := authenticatedRequest(t, "DELETE", "/api/admin/posts/"+strconv.FormatInt(uploaded.ID, 10), nil)
	req3.SetPathValue("id", strconv.FormatInt(uploaded.ID, 10))
	resp3 := httptest.NewRecorder()
	AdminDeletePost(resp3, req3)
	if resp3.Code != http.StatusOK {
		t.Fatalf("delete expected 200, got %d", resp3.Code)
	}
	deletes := findAudit(t, db.AuditFilter{Action: "post.delete", EntityID: strconv.FormatInt(uploaded.ID, 10)})
	if len(deletes) != 1 || !strings.Contains(deletes[0].Summary, "Audit Soup v2") {
		t.Errorf("unexpected delete audit rows: %+v", deletes)
	}
}

func TestAuditCommentAndUserAdminActions(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()

	post, err := db.CreatePost("Comment Post", "", "photo", "x.jpg", "x.jpg", false)
	if err != nil {
		t.Fatalf("CreatePost: %v", err)
	}
	req := authenticatedRequest(t, "POST", "/api/posts/"+strconv.FormatInt(post.ID, 10)+"/comments", strings.NewReader(`{"body":"Hello audit"}`))
	req.SetPathValue("id", strconv.FormatInt(post.ID, 10))
	req.RemoteAddr = "203.0.113.60:6000"
	resp := httptest.NewRecorder()
	CreateComment(resp, req)
	if resp.Code != http.StatusCreated {
		t.Fatalf("comment expected 201, got %d: %s", resp.Code, resp.Body.String())
	}
	var comment db.Comment
	json.NewDecoder(resp.Body).Decode(&comment)
	rows := findAudit(t, db.AuditFilter{Action: "comment.create"})
	if len(rows) != 1 {
		t.Fatalf("expected 1 comment.create row, got %d", len(rows))
	}
	if rows[0].EntityType != "comment" || rows[0].EntityID != strconv.FormatInt(comment.ID, 10) {
		t.Errorf("unexpected entity: %s #%s", rows[0].EntityType, rows[0].EntityID)
	}
	if rows[0].IP != "203.0.113.60" || !strings.Contains(string(rows[0].Metadata), fmt.Sprintf(`"post_id":%d`, post.ID)) {
		t.Errorf("unexpected comment audit: %+v (%s)", rows[0], rows[0].Metadata)
	}

	// Admin deletes the comment.
	delReq := authenticatedRequest(t, "DELETE", "/api/admin/comments/"+strconv.FormatInt(comment.ID, 10), nil)
	delReq.SetPathValue("id", strconv.FormatInt(comment.ID, 10))
	delResp := httptest.NewRecorder()
	AdminDeleteComment(delResp, delReq)
	if delResp.Code != http.StatusOK {
		t.Fatalf("delete comment expected 200, got %d", delResp.Code)
	}
	if dels := findAudit(t, db.AuditFilter{Action: "comment.delete", EntityID: strconv.FormatInt(comment.ID, 10)}); len(dels) != 1 {
		t.Errorf("expected 1 comment.delete row, got %d", len(dels))
	}

	// Admin updates another user.
	bobID, err := db.CreateUser("bob@example.com", "bob-secret-password")
	if err != nil {
		t.Fatalf("CreateUser bob: %v", err)
	}
	uReq := authenticatedRequest(t, "PATCH", "/api/admin/users/"+strconv.FormatInt(bobID, 10), strings.NewReader(`{"paid":true,"role":"admin"}`))
	uReq.SetPathValue("id", strconv.FormatInt(bobID, 10))
	uReq.RemoteAddr = "203.0.113.61:6001"
	uResp := httptest.NewRecorder()
	AdminUpdateUser(uResp, uReq)
	if uResp.Code != http.StatusOK {
		t.Fatalf("user update expected 200, got %d: %s", uResp.Code, uResp.Body.String())
	}
	uRows := findAudit(t, db.AuditFilter{Action: "user.update", EntityType: "user", EntityID: strconv.FormatInt(bobID, 10)})
	if len(uRows) != 1 {
		t.Fatalf("expected 1 user.update row, got %d", len(uRows))
	}
	u := uRows[0]
	if u.ActorUsername != "admin" || u.IP != "203.0.113.61" || u.Outcome != "success" {
		t.Errorf("unexpected user.update audit: %+v", u)
	}
	if !strings.Contains(string(u.Metadata), `"paid":true`) || !strings.Contains(string(u.Metadata), `"role":"admin"`) {
		t.Errorf("unexpected user.update metadata: %s", u.Metadata)
	}
	if strings.Contains(auditRowJSON(u), "bob-secret-password") {
		t.Fatal("password leaked into user.update audit")
	}

	// Admin deletes the user.
	dReq := authenticatedRequest(t, "DELETE", "/api/admin/users/"+strconv.FormatInt(bobID, 10), nil)
	dReq.SetPathValue("id", strconv.FormatInt(bobID, 10))
	dResp := httptest.NewRecorder()
	AdminDeleteUser(dResp, dReq)
	if dResp.Code != http.StatusOK {
		t.Fatalf("user delete expected 200, got %d", dResp.Code)
	}
	dRows := findAudit(t, db.AuditFilter{Action: "user.delete", EntityID: strconv.FormatInt(bobID, 10)})
	if len(dRows) != 1 || dRows[0].ActorUsername != "admin" || dRows[0].ActorID != "1" {
		t.Errorf("unexpected user.delete audit: %+v", dRows)
	}
}

func TestAuditTokensNoSecrets(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()

	req := authenticatedRequest(t, "POST", "/api/tokens", strings.NewReader(`{"name":"ci token"}`))
	req.RemoteAddr = "203.0.113.70:7000"
	resp := httptest.NewRecorder()
	CreateToken(resp, req)
	if resp.Code != http.StatusCreated {
		t.Fatalf("CreateToken expected 201, got %d: %s", resp.Code, resp.Body.String())
	}
	var out struct {
		ID    int64  `json:"id"`
		Token string `json:"token"`
	}
	json.NewDecoder(resp.Body).Decode(&out)

	creates := findAudit(t, db.AuditFilter{Action: "auth.token.create"})
	if len(creates) != 1 {
		t.Fatalf("expected 1 token create row, got %d", len(creates))
	}
	c := creates[0]
	if c.EntityType != "token" || c.EntityID != strconv.FormatInt(out.ID, 10) || c.ActorUsername != "admin" || c.IP != "203.0.113.70" {
		t.Errorf("unexpected token.create audit: %+v", c)
	}
	if strings.Contains(auditRowJSON(c), out.Token) || strings.Contains(auditRowJSON(c), hashApiToken(out.Token)) {
		t.Fatal("API token secret/hash leaked into audit")
	}

	revReq := authenticatedRequest(t, "DELETE", "/api/tokens/"+strconv.FormatInt(out.ID, 10), nil)
	revReq.SetPathValue("id", strconv.FormatInt(out.ID, 10))
	revResp := httptest.NewRecorder()
	RevokeToken(revResp, revReq)
	if revResp.Code != http.StatusOK {
		t.Fatalf("RevokeToken expected 200, got %d", revResp.Code)
	}
	revokes := findAudit(t, db.AuditFilter{Action: "auth.token.revoke"})
	if len(revokes) != 1 || revokes[0].EntityID != strconv.FormatInt(out.ID, 10) {
		t.Fatalf("unexpected token revoke audit: %+v", revokes)
	}
	if strings.Contains(auditRowJSON(revokes[0]), out.Token) {
		t.Fatal("API token secret leaked into revoke audit")
	}
}

func TestAuditRedactionSettings(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()

	smtpSecret := "smtp-super-secret-pw"
	gotifySecret := "gotify-super-secret-token"
	body := fmt.Sprintf(`{"smtp_host":"smtp.example.com","smtp_port":587,"username":"mailer","password":%q,"from_addr":"a@example.com","encryption":"tls","gotify_url":"https://gotify.example.com","gotify_token":%q}`, smtpSecret, gotifySecret)
	req := authenticatedRequest(t, "PUT", "/api/admin/settings/email", strings.NewReader(body))
	resp := httptest.NewRecorder()
	AdminUpdateEmailSettings(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("email settings expected 200, got %d: %s", resp.Code, resp.Body.String())
	}
	rows := findAudit(t, db.AuditFilter{Action: "settings.email.update"})
	if len(rows) != 1 {
		t.Fatalf("expected 1 settings.email.update row, got %d", len(rows))
	}
	raw := auditRowJSON(rows[0])
	if strings.Contains(raw, smtpSecret) || strings.Contains(raw, gotifySecret) {
		t.Fatalf("secret leaked into audit row: %s", raw)
	}
	if !strings.Contains(string(rows[0].Metadata), `"password_changed":true`) {
		t.Errorf("expected password_changed flag, got %s", rows[0].Metadata)
	}

	vapidPriv := "vapid-private-key-secret"
	fcmPriv := "fcm-private-key-secret"
	nBody := fmt.Sprintf(`{"enabled":true,"new_post_enabled":true,"web_push_enabled":true,"fcm_enabled":true,"vapid_public_key":"pub","vapid_private_key":%q,"fcm_project_id":"proj","fcm_client_email":"svc@example.com","fcm_private_key":%q}`, vapidPriv, fcmPriv)
	nReq := authenticatedRequest(t, "PUT", "/api/admin/settings/notifications", strings.NewReader(nBody))
	nResp := httptest.NewRecorder()
	AdminUpdateNotificationSettings(nResp, nReq)
	if nResp.Code != http.StatusOK {
		t.Fatalf("notification settings expected 200, got %d: %s", nResp.Code, nResp.Body.String())
	}
	nRows := findAudit(t, db.AuditFilter{Action: "settings.notifications.update"})
	if len(nRows) != 1 {
		t.Fatalf("expected 1 settings.notifications.update row, got %d", len(nRows))
	}
	nRaw := auditRowJSON(nRows[0])
	if strings.Contains(nRaw, vapidPriv) || strings.Contains(nRaw, fcmPriv) {
		t.Fatalf("private key leaked into audit row: %s", nRaw)
	}

	// Device token registration must not persist the token itself.
	deviceToken := "fcm-device-token-secret-value"
	dReq := authenticatedRequest(t, "POST", "/api/notifications/devices", strings.NewReader(`{"token":"`+deviceToken+`","platform":"android"}`))
	dResp := httptest.NewRecorder()
	RegisterDeviceToken(dResp, dReq)
	if dResp.Code != http.StatusOK {
		t.Fatalf("device register expected 200, got %d: %s", dResp.Code, dResp.Body.String())
	}
	dRows := findAudit(t, db.AuditFilter{Action: "notification.device.register"})
	if len(dRows) != 1 {
		t.Fatalf("expected 1 device register audit row, got %d", len(dRows))
	}
	if strings.Contains(auditRowJSON(dRows[0]), deviceToken) {
		t.Fatal("device push token leaked into audit")
	}
}

func TestAuditAdminAPIAuthAndFilters(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()

	// Create a couple of audit rows from different actors/IPs.
	post, _ := db.CreatePost("API Post", "", "photo", "x.jpg", "x.jpg", false)
	req := authenticatedRequest(t, "POST", "/api/posts/"+strconv.FormatInt(post.ID, 10)+"/comments", strings.NewReader(`{"body":"api audit"}`))
	req.SetPathValue("id", strconv.FormatInt(post.ID, 10))
	req.RemoteAddr = "203.0.113.80:8000"
	CreateComment(httptest.NewRecorder(), req)

	if _, err := db.RecordAudit(db.AuditEntry{
		ActorType: "admin", ActorID: "1", ActorUsername: "admin", ActorRole: "admin",
		AuthMethod: "session", IP: "203.0.113.81", Action: "post.delete", EntityType: "post", EntityID: "99",
		Summary: "admin deleted post #99", Metadata: json.RawMessage(`{}`), Outcome: "success", HTTPStatus: 200,
	}); err != nil {
		t.Fatalf("RecordAudit: %v", err)
	}

	wrapped := AdminAuth(http.HandlerFunc(AdminListAuditLog))

	// Unauthenticated.
	unauth := httptest.NewRecorder()
	wrapped.ServeHTTP(unauth, httptest.NewRequest("GET", "/api/admin/audit", nil))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without session, got %d", unauth.Code)
	}

	// Non-admin session must be rejected.
	normalID, _ := db.CreateUser("normal@example.com", "normalpass")
	normalSession, _ := db.CreateUserSession(normalID)
	nonAdminReq := httptest.NewRequest("GET", "/api/admin/audit", nil)
	nonAdminReq.AddCookie(&http.Cookie{Name: "session_token", Value: normalSession.Token})
	nonAdminResp := httptest.NewRecorder()
	wrapped.ServeHTTP(nonAdminResp, nonAdminReq)
	if nonAdminResp.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for non-admin, got %d", nonAdminResp.Code)
	}

	// Admin session can query and filter.
	adminSession, _ := db.CreateUserSession(1)
	adminReq := httptest.NewRequest("GET", "/api/admin/audit?action=post.delete&actor=admin&ip=203.0.113.81&status=success", nil)
	adminReq.AddCookie(&http.Cookie{Name: "session_token", Value: adminSession.Token})
	adminResp := httptest.NewRecorder()
	wrapped.ServeHTTP(adminResp, adminReq)
	if adminResp.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin, got %d: %s", adminResp.Code, adminResp.Body.String())
	}
	var payload struct {
		Entries []db.AuditEntry `json:"entries"`
		Total   int             `json:"total"`
	}
	if err := json.NewDecoder(adminResp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode audit response: %v", err)
	}
	if payload.Total != 1 || len(payload.Entries) != 1 || payload.Entries[0].Action != "post.delete" {
		t.Fatalf("unexpected filtered audit payload: %+v", payload)
	}

	// Date filter that excludes everything.
	dateReq := httptest.NewRequest("GET", "/api/admin/audit?from=2099-01-01", nil)
	dateReq.AddCookie(&http.Cookie{Name: "session_token", Value: adminSession.Token})
	dateResp := httptest.NewRecorder()
	wrapped.ServeHTTP(dateResp, dateReq)
	var datePayload struct {
		Entries []db.AuditEntry `json:"entries"`
		Total   int             `json:"total"`
	}
	json.NewDecoder(dateResp.Body).Decode(&datePayload)
	if dateResp.Code != http.StatusOK || datePayload.Total != 0 || len(datePayload.Entries) != 0 {
		t.Fatalf("expected empty result for future date, got %d %+v", dateResp.Code, datePayload)
	}

	// Comment row is visible via entity filter.
	entReq := httptest.NewRequest("GET", "/api/admin/audit?entity_type=comment&limit=10", nil)
	entReq.AddCookie(&http.Cookie{Name: "session_token", Value: adminSession.Token})
	entResp := httptest.NewRecorder()
	wrapped.ServeHTTP(entResp, entReq)
	json.NewDecoder(entResp.Body).Decode(&payload)
	if payload.Total != 1 || payload.Entries[0].Action != "comment.create" {
		t.Fatalf("unexpected entity filter result: %+v", payload)
	}
}

func TestAuditFallbackMiddleware(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()

	// A mutation handler with no explicit audit gets a generic row.
	h := AuditFallback(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	req := httptest.NewRequest("POST", "/api/unlogged/42", bytes.NewReader(nil))
	req.RemoteAddr = "203.0.113.90:9000"
	req.Header.Set("X-User-ID", "1")
	req.Header.Set("X-User-Role", "admin")
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, req)
	if resp.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", resp.Code)
	}
	rows := findAudit(t, db.AuditFilter{Action: "http.post./api/unlogged/42"})
	if len(rows) != 1 {
		t.Fatalf("expected 1 generic fallback row, got %d", len(rows))
	}
	r := rows[0]
	if r.Outcome != "denied" || r.HTTPStatus != http.StatusForbidden || r.ActorID != "1" || r.IP != "203.0.113.90" {
		t.Errorf("unexpected fallback row: %+v", r)
	}

	// An explicit audit marks the request, so the fallback does not double-log.
	explicit := AuditFallback(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auditRequest(r, AuditEvent{Action: "custom.action", EntityType: "post", EntityID: "1", Summary: "custom"})
		w.WriteHeader(http.StatusNoContent)
	}))
	req2 := httptest.NewRequest("POST", "/api/explicit", nil)
	req2.Header.Set("X-User-ID", "1")
	req2.Header.Set("X-User-Role", "admin")
	explicit.ServeHTTP(httptest.NewRecorder(), req2)

	if got := findAudit(t, db.AuditFilter{Action: "custom.action"}); len(got) != 1 {
		t.Fatalf("expected 1 explicit audit row, got %d", len(got))
	}
	if got := findAudit(t, db.AuditFilter{Action: "http.post./api/explicit"}); len(got) != 0 {
		t.Fatalf("fallback double-logged explicit request: %+v", got)
	}
}

func TestAuditXFFNotTrustedFromPublicPeer(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()

	req := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"email":"admin","password":"nope-incorrect"}`))
	req.RemoteAddr = "203.0.113.100:1234"
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	req.Header.Set("X-Real-IP", "5.6.7.8")
	Login(httptest.NewRecorder(), req)

	rows := findAudit(t, db.AuditFilter{Action: "auth.login.failure"})
	if len(rows) != 1 {
		t.Fatalf("expected 1 failure row, got %d", len(rows))
	}
	if rows[0].IP != "203.0.113.100" {
		t.Fatalf("public peer XFF must not be trusted: got ip %q", rows[0].IP)
	}
}
