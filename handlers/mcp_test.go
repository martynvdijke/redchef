package handlers

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"redchef/db"
)

type mcpTestFixture struct {
	mux          http.Handler
	ownerToken   string
	viewerToken  string
	revokedToken string
	expiredToken string
	ownerID      int64
	viewerID     int64
	publishedID  int64
	lockedID     int64
	draftID      int64
	scheduledID  int64
	draftComment int64
}

func newMCPTestFixture(t *testing.T) *mcpTestFixture {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "mcp_test.db")
	if err := db.Init(dbPath); err != nil {
		t.Fatalf("init db: %v", err)
	}
	oldUploadDir := uploadDir
	uploadDir = t.TempDir()
	t.Cleanup(func() {
		ProcessWG.Wait()
		uploadDir = oldUploadDir
		if db.DB != nil {
			_ = db.DB.Close()
		}
	})

	ownerID, err := db.CreateUser("owner@example.com", "test-pass-123")
	if err != nil {
		t.Fatalf("create owner: %v", err)
	}
	viewerID, err := db.CreateUser("viewer@example.com", "test-pass-456")
	if err != nil {
		t.Fatalf("create viewer: %v", err)
	}
	if u, err := db.GetUserByID(ownerID); err != nil || u.Role != "admin" {
		t.Fatalf("expected first user to be admin, got %+v err=%v", u, err)
	}

	// Published photo post, not locked.
	published, err := db.CreatePost("Published Pasta", "boil water", "photo", "pasta.jpg", "pasta-thumb.jpg", false)
	if err != nil {
		t.Fatalf("create published post: %v", err)
	}
	if err := db.UpdatePostRecipe(published.ID, db.RecipeData{
		Ingredients: []string{"pasta", "water"},
		Steps:       []string{"boil water", "add pasta"},
		Servings:    2,
		PrepMinutes: 5,
		CookMinutes: 10,
	}); err != nil {
		t.Fatalf("set published recipe: %v", err)
	}
	if err := db.SetPostTags(published.ID, []string{"pasta", "dinner"}); err != nil {
		t.Fatalf("set published tags: %v", err)
	}

	// Published video post that is locked.
	locked, err := db.CreatePost("Locked Recipe", "members only", "video", "locked.mp4", "locked-thumb.jpg", true)
	if err != nil {
		t.Fatalf("create locked post: %v", err)
	}
	if err := db.UpdatePostRecipe(locked.ID, db.RecipeData{
		Ingredients: []string{"secret spice"},
		Steps:       []string{"secret step"},
	}); err != nil {
		t.Fatalf("set locked recipe: %v", err)
	}
	if err := db.SetPostTags(locked.ID, []string{"pasta", "secret"}); err != nil {
		t.Fatalf("set locked tags: %v", err)
	}

	// Draft post: not publicly visible.
	draft, err := db.CreatePost("Draft Secret", "unpublished", "photo", "draft.jpg", "draft-thumb.jpg", false)
	if err != nil {
		t.Fatalf("create draft post: %v", err)
	}
	if err := db.SetPostStatus(draft.ID, db.PostStatusDraft, nil); err != nil {
		t.Fatalf("set draft status: %v", err)
	}
	if err := db.UpdatePostRecipe(draft.ID, db.RecipeData{
		Ingredients: []string{"draft ingredient"},
		Steps:       []string{"draft step"},
	}); err != nil {
		t.Fatalf("set draft recipe: %v", err)
	}
	if err := db.SetPostTags(draft.ID, []string{"drafttag"}); err != nil {
		t.Fatalf("set draft tags: %v", err)
	}

	// Published but scheduled in the future: not publicly visible yet.
	scheduled, err := db.CreatePost("Scheduled Future", "not due", "photo", "scheduled.jpg", "scheduled-thumb.jpg", false)
	if err != nil {
		t.Fatalf("create scheduled post: %v", err)
	}
	future := time.Now().UTC().Add(48 * time.Hour)
	if err := db.SetPostStatus(scheduled.ID, db.PostStatusPublished, &future); err != nil {
		t.Fatalf("set scheduled status: %v", err)
	}
	if err := db.SetPostTags(scheduled.ID, []string{"future"}); err != nil {
		t.Fatalf("set scheduled tags: %v", err)
	}

	// Comments: two on the published post, one on the draft.
	if _, err := db.CreateComment(published.ID, ownerID, nil, "great recipe"); err != nil {
		t.Fatalf("create owner comment: %v", err)
	}
	if _, err := db.CreateComment(published.ID, viewerID, nil, "needs salt"); err != nil {
		t.Fatalf("create viewer comment: %v", err)
	}
	draftComment, err := db.CreateComment(draft.ID, ownerID, nil, "draft note")
	if err != nil {
		t.Fatalf("create draft comment: %v", err)
	}

	// Favourites: each user has a different favourite.
	if _, err := db.ToggleFavourite(ownerID, published.ID); err != nil {
		t.Fatalf("owner favourite: %v", err)
	}
	if _, err := db.ToggleFavourite(viewerID, locked.ID); err != nil {
		t.Fatalf("viewer favourite: %v", err)
	}

	ownerToken := "rc_owner_test_token_1234567890"
	if _, err := db.CreateApiToken(ownerID, "owner-mcp", hashApiToken(ownerToken)); err != nil {
		t.Fatalf("create owner token: %v", err)
	}
	viewerToken := "rc_viewer_test_token_1234567890"
	if _, err := db.CreateApiToken(viewerID, "viewer-mcp", hashApiToken(viewerToken)); err != nil {
		t.Fatalf("create viewer token: %v", err)
	}
	revokedToken := "rc_revoked_test_token_1234567890"
	revokedID, err := db.CreateApiToken(ownerID, "revoked-mcp", hashApiToken(revokedToken))
	if err != nil {
		t.Fatalf("create revoked token: %v", err)
	}
	if !db.RevokeApiToken(revokedID, ownerID) {
		t.Fatalf("revoke token failed")
	}
	expiredToken := "rc_expired_test_token_1234567890"
	if _, err := db.DB.Exec(
		"INSERT INTO api_tokens (user_id, name, token_hash, expires_at) VALUES (?, ?, ?, ?)",
		ownerID, "expired-mcp", hashApiToken(expiredToken), "2000-01-01 00:00:00",
	); err != nil {
		t.Fatalf("create expired token: %v", err)
	}

	mux := http.NewServeMux()
	mux.Handle("/api/mcp", MCPAuth(http.HandlerFunc(MCP)))

	return &mcpTestFixture{
		mux:          mux,
		ownerToken:   ownerToken,
		viewerToken:  viewerToken,
		revokedToken: revokedToken,
		expiredToken: expiredToken,
		ownerID:      ownerID,
		viewerID:     viewerID,
		publishedID:  published.ID,
		lockedID:     locked.ID,
		draftID:      draft.ID,
		scheduledID:  scheduled.ID,
		draftComment: draftComment.ID,
	}
}

func mcpRequest(t *testing.T, mux http.Handler, token, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/api/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func mcpPostRaw(t *testing.T, mux http.Handler, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	return mcpRequest(t, mux, token, http.MethodPost, body)
}

func mcpPostJSON(t *testing.T, mux http.Handler, token string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return mcpPostRaw(t, mux, token, string(b))
}

type mcpTestEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func decodeMCPEnvelope(t *testing.T, w *httptest.ResponseRecorder) mcpTestEnvelope {
	t.Helper()
	var env mcpTestEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("invalid JSON-RPC envelope (%q): %v", w.Body.String(), err)
	}
	return env
}

func callMCPTool(t *testing.T, mux http.Handler, token, name string, args any) (map[string]any, bool, string) {
	t.Helper()
	w := mcpPostJSON(t, mux, token, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": name, "arguments": args},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("tool %s: expected HTTP 200, got %d: %s", name, w.Code, w.Body.String())
	}
	env := decodeMCPEnvelope(t, w)
	if env.Error != nil {
		t.Fatalf("tool %s: unexpected RPC error %+v", name, env.Error)
	}
	var result struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent map[string]any `json:"structuredContent"`
		IsError           bool           `json:"isError"`
	}
	if err := json.Unmarshal(env.Result, &result); err != nil {
		t.Fatalf("tool %s: invalid result: %v", name, err)
	}
	text := ""
	if len(result.Content) > 0 {
		text = result.Content[0].Text
	}
	return result.StructuredContent, result.IsError, text
}

func mcpMapSlice(t *testing.T, v any) []map[string]any {
	t.Helper()
	arr, ok := v.([]any)
	if !ok {
		t.Fatalf("expected array, got %T", v)
	}
	out := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("expected object item, got %T", item)
		}
		out = append(out, m)
	}
	return out
}

func mcpNum(v any) int {
	if f, ok := v.(float64); ok {
		return int(f)
	}
	return -1
}

func TestMCP_AuthAndMethod(t *testing.T) {
	fx := newMCPTestFixture(t)
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`

	// Non-POST methods return 405 with Allow: POST before auth.
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		w := mcpRequest(t, fx.mux, "", method, "")
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: expected 405, got %d", method, w.Code)
		}
		if got := w.Header().Get("Allow"); got != "POST" {
			t.Errorf("%s: expected Allow: POST, got %q", method, got)
		}
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: expected Cache-Control: no-store, got %q", method, got)
		}
		if env := decodeMCPEnvelope(t, w); env.Error == nil || env.Error.Code != -32600 {
			t.Errorf("%s: expected JSON-RPC error -32600, got %+v", method, env.Error)
		}
	}

	// Missing bearer token.
	w := mcpPostRaw(t, fx.mux, "", ping)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("no token: expected 401, got %d: %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("no token: expected WWW-Authenticate: Bearer, got %q", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("no token: expected Cache-Control: no-store, got %q", got)
	}
	if env := decodeMCPEnvelope(t, w); env.Error == nil || env.Error.Code != -32001 {
		t.Errorf("no token: expected JSON-RPC error -32001, got %+v", env.Error)
	}

	// Invalid, revoked and expired tokens are rejected uniformly.
	for name, token := range map[string]string{
		"invalid": "rc_not_a_real_token",
		"revoked": fx.revokedToken,
		"expired": fx.expiredToken,
	} {
		w := mcpPostRaw(t, fx.mux, token, ping)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s token: expected 401, got %d", name, w.Code)
		}
		if got := w.Header().Get("WWW-Authenticate"); got != "Bearer" {
			t.Errorf("%s token: expected WWW-Authenticate: Bearer, got %q", name, got)
		}
	}

	// A browser session cookie alone must not authenticate this route.
	session, err := db.CreateUserSession(fx.ownerID)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(ping))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "session_token", Value: session.Token})
	rec := httptest.NewRecorder()
	fx.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("cookie-only auth: expected 401, got %d", rec.Code)
	}

	// A valid personal API token works and marks last_used_at.
	w = mcpPostRaw(t, fx.mux, fx.ownerToken, ping)
	if w.Code != http.StatusOK {
		t.Fatalf("valid token: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var lastUsed *string
	if err := db.DB.QueryRow("SELECT last_used_at FROM api_tokens WHERE name = 'owner-mcp'").Scan(&lastUsed); err != nil {
		t.Fatalf("query last_used_at: %v", err)
	}
	if lastUsed == nil || *lastUsed == "" {
		t.Error("expected valid MCP use to update last_used_at")
	}

	// Env fallback token is inactive when empty, then active when set.
	t.Setenv(mcpEnvTokenVar, "")
	if w := mcpPostRaw(t, fx.mux, "env-secret-token", ping); w.Code != http.StatusUnauthorized {
		t.Errorf("env token while unset: expected 401, got %d", w.Code)
	}
	t.Setenv(mcpEnvTokenVar, "env-secret-token")
	if w := mcpPostRaw(t, fx.mux, "env-secret-token", ping); w.Code != http.StatusOK {
		t.Errorf("env token while set: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if w := mcpPostRaw(t, fx.mux, "env-wrong-token", ping); w.Code != http.StatusUnauthorized {
		t.Errorf("wrong env token: expected 401, got %d", w.Code)
	}
	// Personal tokens still work while the env token is configured.
	if w := mcpPostRaw(t, fx.mux, fx.ownerToken, ping); w.Code != http.StatusOK {
		t.Errorf("personal token with env set: expected 200, got %d", w.Code)
	}
}

func TestMCP_LifecycleToolsListAndPing(t *testing.T) {
	fx := newMCPTestFixture(t)

	w := mcpPostRaw(t, fx.mux, fx.ownerToken, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("initialize: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("MCP-Protocol-Version"); got != "2025-03-26" {
		t.Errorf("initialize header MCP-Protocol-Version = %q, want 2025-03-26", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("initialize header Cache-Control = %q, want no-store", got)
	}
	env := decodeMCPEnvelope(t, w)
	if env.Error != nil {
		t.Fatalf("initialize RPC error: %+v", env.Error)
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools struct {
				ListChanged bool `json:"listChanged"`
			} `json:"tools"`
		} `json:"capabilities"`
		ServerInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(env.Result, &init); err != nil {
		t.Fatalf("decode initialize result: %v", err)
	}
	if init.ProtocolVersion != "2025-03-26" {
		t.Errorf("negotiated protocol = %q, want 2025-03-26", init.ProtocolVersion)
	}
	if init.ServerInfo.Name != "redchef" || init.ServerInfo.Version != "1.0.0" {
		t.Errorf("unexpected serverInfo: %+v", init.ServerInfo)
	}
	if init.Capabilities.Tools.ListChanged {
		t.Error("capabilities.tools.listChanged must be false")
	}
	if init.Instructions == "" {
		t.Error("expected non-empty instructions")
	}

	// Every supported protocol version negotiates; unknown falls back.
	for _, version := range []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"} {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":%q}}`, version)
		w := mcpPostRaw(t, fx.mux, fx.ownerToken, body)
		env := decodeMCPEnvelope(t, w)
		var out struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if err := json.Unmarshal(env.Result, &out); err != nil {
			t.Fatalf("decode %s: %v", version, err)
		}
		if out.ProtocolVersion != version {
			t.Errorf("protocol %s: got %q", version, out.ProtocolVersion)
		}
	}
	w = mcpPostRaw(t, fx.mux, fx.ownerToken, `{"jsonrpc":"2.0","id":3,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`)
	env = decodeMCPEnvelope(t, w)
	var fallback struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := json.Unmarshal(env.Result, &fallback); err != nil {
		t.Fatalf("decode fallback: %v", err)
	}
	if fallback.ProtocolVersion != mcpLegacyProtocol {
		t.Errorf("unknown protocol fallback = %q, want %q", fallback.ProtocolVersion, mcpLegacyProtocol)
	}

	// Notification: 202 with empty body.
	wn := mcpPostRaw(t, fx.mux, fx.ownerToken, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if wn.Code != http.StatusAccepted {
		t.Errorf("notification: expected 202, got %d", wn.Code)
	}
	if wn.Body.Len() != 0 {
		t.Errorf("notification: expected empty body, got %q", wn.Body.String())
	}

	// ping.
	wp := mcpPostRaw(t, fx.mux, fx.ownerToken, `{"jsonrpc":"2.0","id":4,"method":"ping"}`)
	penv := decodeMCPEnvelope(t, wp)
	if penv.Error != nil {
		t.Fatalf("ping RPC error: %+v", penv.Error)
	}
	if strings.TrimSpace(string(penv.Result)) != "{}" {
		t.Errorf("ping result = %s, want {}", penv.Result)
	}

	// tools/list.
	wl := mcpPostRaw(t, fx.mux, fx.ownerToken, `{"jsonrpc":"2.0","id":5,"method":"tools/list"}`)
	if wl.Code != http.StatusOK {
		t.Fatalf("tools/list: expected 200, got %d", wl.Code)
	}
	if got := wl.Header().Get("MCP-Protocol-Version"); got == "" {
		t.Error("tools/list missing MCP-Protocol-Version header")
	}
	if got := wl.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("tools/list Cache-Control = %q, want no-store", got)
	}
	lenv := decodeMCPEnvelope(t, wl)
	if lenv.Error != nil {
		t.Fatalf("tools/list RPC error: %+v", lenv.Error)
	}
	var list struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(lenv.Result, &list); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	names := map[string]bool{}
	for _, tool := range list.Tools {
		names[tool.Name] = true
		if tool.Description == "" {
			t.Errorf("tool %s has empty description", tool.Name)
		}
		if tool.InputSchema["type"] != "object" {
			t.Errorf("tool %s schema type = %v, want object", tool.Name, tool.InputSchema["type"])
		}
		if tool.InputSchema["additionalProperties"] != false {
			t.Errorf("tool %s schema additionalProperties = %v, want false", tool.Name, tool.InputSchema["additionalProperties"])
		}
	}
	for _, want := range []string{"list_posts", "get_post", "list_tags", "list_favourites", "list_comments", "get_summary"} {
		if !names[want] {
			t.Errorf("tools/list missing %s", want)
		}
	}
}

func TestMCP_ToolsAndScoping(t *testing.T) {
	fx := newMCPTestFixture(t)

	// list_posts with a personal token only returns publicly visible posts.
	out, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "list_posts", map[string]any{})
	if isErr {
		t.Fatalf("list_posts: %s", text)
	}
	if mcpNum(out["count"]) != 2 || mcpNum(out["total"]) != 2 {
		t.Fatalf("list_posts visible: count=%v total=%v", out["count"], out["total"])
	}
	posts := mcpMapSlice(t, out["posts"])
	titles := map[string]bool{}
	for _, p := range posts {
		titles[p["title"].(string)] = true
		if p["title"] == "Draft Secret" || p["title"] == "Scheduled Future" {
			t.Errorf("unpublished post leaked in list_posts: %+v", p)
		}
		if _, has := p["recipe"]; has {
			t.Errorf("list_posts summary should not include full recipe: %+v", p)
		}
	}
	if !titles["Published Pasta"] || !titles["Locked Recipe"] {
		t.Errorf("unexpected visible posts: %+v", titles)
	}

	// Search filter.
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "list_posts", map[string]any{"search": "pasta"})
	if isErr {
		t.Fatalf("list_posts search: %s", text)
	}
	posts = mcpMapSlice(t, out["posts"])
	if len(posts) != 1 || posts[0]["title"] != "Published Pasta" {
		t.Errorf("search 'pasta' expected only Published Pasta, got %+v", posts)
	}

	// Tag and type filters.
	out, _, _ = callMCPTool(t, fx.mux, fx.ownerToken, "list_posts", map[string]any{"tag": "pasta"})
	if mcpNum(out["count"]) != 2 {
		t.Errorf("tag 'pasta' expected 2, got %v", out["count"])
	}
	out, _, _ = callMCPTool(t, fx.mux, fx.ownerToken, "list_posts", map[string]any{"type": "video"})
	posts = mcpMapSlice(t, out["posts"])
	if len(posts) != 1 || posts[0]["title"] != "Locked Recipe" {
		t.Errorf("type video expected Locked Recipe, got %+v", posts)
	}

	// Status draft/all rejected for a normal personal token.
	for _, status := range []string{"draft", "all"} {
		if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "list_posts", map[string]any{"status": status}); !isErr || !strings.Contains(text, "full-data") {
			t.Errorf("status %q with personal token: expected full-data error, isErr=%v text=%q", status, isErr, text)
		}
	}

	// Limit clamping and offset.
	out, _, _ = callMCPTool(t, fx.mux, fx.ownerToken, "list_posts", map[string]any{"limit": 1})
	if mcpNum(out["count"]) != 1 || mcpNum(out["total"]) != 2 || mcpNum(out["limit"]) != 1 {
		t.Errorf("limit 1: %+v", out)
	}
	out, _, _ = callMCPTool(t, fx.mux, fx.ownerToken, "list_posts", map[string]any{"limit": 100000})
	if mcpNum(out["count"]) != 2 || mcpNum(out["limit"]) != mcpMaxListLimit {
		t.Errorf("limit clamp: count=%v limit=%v", out["count"], out["limit"])
	}
	out, _, _ = callMCPTool(t, fx.mux, fx.ownerToken, "list_posts", map[string]any{"limit": 1, "offset": 1})
	if mcpNum(out["count"]) != 1 || mcpNum(out["offset"]) != 1 {
		t.Errorf("offset 1: %+v", out)
	}

	// Invalid filters are tool errors.
	for name, args := range map[string]map[string]any{
		"bad status": {"status": "archived"},
		"bad type":   {"type": "audio"},
		"bad sort":   {"sort": "random"},
	} {
		if _, isErr, _ := callMCPTool(t, fx.mux, fx.ownerToken, "list_posts", args); !isErr {
			t.Errorf("%s: expected tool error", name)
		}
	}

	// get_post: published post detail, recipe gated appropriately.
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "get_post", map[string]any{"id": fx.publishedID})
	if isErr {
		t.Fatalf("get_post published: %s", text)
	}
	if out["title"] != "Published Pasta" || out["unlocked"] != true || out["media_url"] != "/uploads/pasta.jpg" {
		t.Errorf("unexpected published post detail: %+v", out)
	}
	if out["favourited"] != true || mcpNum(out["comment_count"]) != 2 || mcpNum(out["favourite_count"]) != 1 {
		t.Errorf("unexpected engagement fields: favourite=%v comments=%v favs=%v", out["favourited"], out["comment_count"], out["favourite_count"])
	}
	recipe := out["recipe"].(map[string]any)
	if len(mcpSliceStrings(t, recipe["ingredients"])) != 2 || len(mcpSliceStrings(t, recipe["steps"])) != 2 {
		t.Errorf("expected full recipe for unlocked post: %+v", recipe)
	}
	tags := mcpSliceStrings(t, out["tags"])
	if len(tags) != 2 {
		t.Errorf("expected 2 tags, got %+v", tags)
	}

	// Locked post: normal non-paid viewer gets no ingredients/steps or media URL.
	out, isErr, text = callMCPTool(t, fx.mux, fx.viewerToken, "get_post", map[string]any{"id": fx.lockedID})
	if isErr {
		t.Fatalf("get_post locked viewer: %s", text)
	}
	if out["unlocked"] != false || out["media_url"] != nil {
		t.Errorf("locked post should be locked for paid-less viewer: unlocked=%v media_url=%v", out["unlocked"], out["media_url"])
	}
	recipe = out["recipe"].(map[string]any)
	if len(mcpSliceStrings(t, recipe["ingredients"])) != 0 || len(mcpSliceStrings(t, recipe["steps"])) != 0 {
		t.Errorf("locked recipe leaked to viewer: %+v", recipe)
	}
	if strings.Contains(text, "secret spice") || strings.Contains(text, "secret step") {
		t.Errorf("locked recipe text leaked: %s", text)
	}

	// Locked post: admin-paid token owner and full-data env token can read it.
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "get_post", map[string]any{"id": fx.lockedID})
	if isErr {
		t.Fatalf("get_post locked owner: %s", text)
	}
	if out["unlocked"] != true || out["media_url"] != "/uploads/locked.mp4" {
		t.Errorf("admin-paid owner should unlock locked post: %+v", out)
	}

	// Draft is hidden from a personal token but visible to the env token.
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "get_post", map[string]any{"id": fx.draftID}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("draft via personal token: expected not found, isErr=%v text=%q", isErr, text)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "get_post", map[string]any{"id": fx.scheduledID}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("scheduled via personal token: expected not found, isErr=%v text=%q", isErr, text)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "get_post", map[string]any{}); !isErr || !strings.Contains(text, "id is required") {
		t.Errorf("missing id: expected tool error, isErr=%v text=%q", isErr, text)
	}

	// list_tags only counts publicly visible posts.
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "list_tags", map[string]any{})
	if isErr {
		t.Fatalf("list_tags: %s", text)
	}
	tagsOut := mcpMapSlice(t, out["tags"])
	tagCounts := map[string]int{}
	for _, tg := range tagsOut {
		tagCounts[tg["name"].(string)] = mcpNum(tg["count"])
	}
	if tagCounts["pasta"] != 2 || tagCounts["dinner"] != 1 || tagCounts["secret"] != 1 {
		t.Errorf("unexpected tag counts: %+v", tagCounts)
	}
	if _, ok := tagCounts["drafttag"]; ok {
		t.Errorf("draft tag leaked: %+v", tagCounts)
	}
	if _, ok := tagCounts["future"]; ok {
		t.Errorf("scheduled-only tag leaked: %+v", tagCounts)
	}

	// list_favourites is scoped to the token owner.
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "list_favourites", map[string]any{})
	if isErr {
		t.Fatalf("list_favourites owner: %s", text)
	}
	posts = mcpMapSlice(t, out["posts"])
	if len(posts) != 1 || posts[0]["title"] != "Published Pasta" || mcpNum(out["total"]) != 1 {
		t.Errorf("owner favourites: %+v", posts)
	}
	out, isErr, text = callMCPTool(t, fx.mux, fx.viewerToken, "list_favourites", map[string]any{})
	if isErr {
		t.Fatalf("list_favourites viewer: %s", text)
	}
	posts = mcpMapSlice(t, out["posts"])
	if len(posts) != 1 || posts[0]["title"] != "Locked Recipe" {
		t.Errorf("viewer favourites leaked/mismatched: %+v", posts)
	}

	// list_comments returns comments without leaking emails.
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "list_comments", map[string]any{"post_id": fx.publishedID})
	if isErr {
		t.Fatalf("list_comments: %s", text)
	}
	comments := mcpMapSlice(t, out["comments"])
	if len(comments) != 2 || mcpNum(out["total"]) != 2 || mcpNum(out["count"]) != 2 {
		t.Errorf("unexpected comments: %+v", out)
	}
	if comments[0]["body"] != "great recipe" || comments[1]["body"] != "needs salt" {
		t.Errorf("unexpected comment bodies: %+v", comments)
	}
	if strings.Contains(text, "owner@example.com") || strings.Contains(text, "viewer@example.com") {
		t.Errorf("comment response leaked emails: %s", text)
	}
	for _, c := range comments {
		if _, has := c["username"]; has {
			t.Errorf("comment should not expose username/email: %+v", c)
		}
	}
	out, _, _ = callMCPTool(t, fx.mux, fx.ownerToken, "list_comments", map[string]any{"post_id": fx.publishedID, "limit": 1})
	if mcpNum(out["count"]) != 1 || mcpNum(out["total"]) != 2 {
		t.Errorf("comment limit: %+v", out)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "list_comments", map[string]any{}); !isErr || !strings.Contains(text, "post_id is required") {
		t.Errorf("missing post_id: isErr=%v text=%q", isErr, text)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "list_comments", map[string]any{"post_id": 999999}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("unknown post comments: isErr=%v text=%q", isErr, text)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "list_comments", map[string]any{"post_id": fx.draftID}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("draft comments via personal token: expected not found, isErr=%v text=%q", isErr, text)
	}

	// get_summary: user-scoped vs full-data env token.
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "get_summary", map[string]any{})
	if isErr {
		t.Fatalf("get_summary owner: %s", text)
	}
	if out["scope"] != "user" || mcpNum(out["total_posts"]) != 2 || mcpNum(out["published_posts"]) != 2 {
		t.Errorf("unexpected user summary: %+v", out)
	}
	if _, has := out["draft_posts"]; has {
		t.Errorf("user summary should not include draft_posts: %+v", out)
	}
	if mcpNum(out["photo_posts"]) != 1 || mcpNum(out["video_posts"]) != 1 {
		t.Errorf("unexpected media counts: %+v", out)
	}
	if mcpNum(out["total_tags"]) != 3 || mcpNum(out["total_comments"]) != 2 {
		t.Errorf("unexpected tag/comment counts: %+v", out)
	}
	if out["latest_post_at"] == "" {
		t.Errorf("expected latest_post_at in summary: %+v", out)
	}
	if strings.Contains(text, "owner@example.com") || strings.Contains(text, "test-pass-123") || strings.Contains(text, "rc_owner_") {
		t.Errorf("summary leaked sensitive data: %s", text)
	}

	// Env token: full-data scope sees drafts, scheduled posts and all comments.
	t.Setenv(mcpEnvTokenVar, "env-secret-token")
	out, isErr, text = callMCPTool(t, fx.mux, "env-secret-token", "list_posts", map[string]any{"status": "all"})
	if isErr {
		t.Fatalf("env list_posts all: %s", text)
	}
	if mcpNum(out["count"]) != 4 || mcpNum(out["total"]) != 4 {
		t.Errorf("env status all: count=%v total=%v", out["count"], out["total"])
	}
	out, _, _ = callMCPTool(t, fx.mux, "env-secret-token", "list_posts", map[string]any{"status": "draft"})
	posts = mcpMapSlice(t, out["posts"])
	if len(posts) != 1 || posts[0]["title"] != "Draft Secret" {
		t.Errorf("env status draft: %+v", posts)
	}
	out, _, _ = callMCPTool(t, fx.mux, "env-secret-token", "list_posts", map[string]any{"status": "published"})
	if mcpNum(out["total"]) != 3 {
		t.Errorf("env status published: expected 3, got %v", out["total"])
	}
	out, isErr, text = callMCPTool(t, fx.mux, "env-secret-token", "get_post", map[string]any{"id": fx.draftID})
	if isErr {
		t.Fatalf("env get_post draft: %s", text)
	}
	if out["title"] != "Draft Secret" || out["status"] != "draft" {
		t.Errorf("env draft detail: %+v", out)
	}
	out, isErr, text = callMCPTool(t, fx.mux, "env-secret-token", "get_post", map[string]any{"id": fx.lockedID})
	if isErr {
		t.Fatalf("env get_post locked: %s", text)
	}
	recipe = out["recipe"].(map[string]any)
	if out["unlocked"] != true || len(mcpSliceStrings(t, recipe["ingredients"])) != 1 {
		t.Errorf("env token should unlock full recipe: %+v", out)
	}
	out, isErr, text = callMCPTool(t, fx.mux, "env-secret-token", "list_comments", map[string]any{"post_id": fx.draftID})
	if isErr {
		t.Fatalf("env list_comments draft: %s", text)
	}
	if mcpNum(out["total"]) != 1 {
		t.Errorf("env draft comments: %+v", out)
	}
	out, isErr, text = callMCPTool(t, fx.mux, "env-secret-token", "list_favourites", map[string]any{})
	if isErr {
		t.Fatalf("env list_favourites: %s", text)
	}
	posts = mcpMapSlice(t, out["posts"])
	if len(posts) != 1 || posts[0]["title"] != "Published Pasta" {
		t.Errorf("env token should map to admin/owner earliest user favourites: %+v", posts)
	}
	out, isErr, text = callMCPTool(t, fx.mux, "env-secret-token", "get_summary", map[string]any{})
	if isErr {
		t.Fatalf("env get_summary: %s", text)
	}
	if out["scope"] != "full" || mcpNum(out["total_posts"]) != 4 || mcpNum(out["published_posts"]) != 3 || mcpNum(out["draft_posts"]) != 1 {
		t.Errorf("unexpected full summary: %+v", out)
	}
	if mcpNum(out["photo_posts"]) != 3 || mcpNum(out["video_posts"]) != 1 {
		t.Errorf("unexpected full media counts: %+v", out)
	}
	if mcpNum(out["total_tags"]) != 5 || mcpNum(out["total_comments"]) != 3 {
		t.Errorf("unexpected full tag/comment counts: %+v", out)
	}
}

func mcpSliceStrings(t *testing.T, v any) []string {
	t.Helper()
	arr, ok := v.([]any)
	if !ok {
		if v == nil {
			return nil
		}
		t.Fatalf("expected array, got %T", v)
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		s, ok := item.(string)
		if !ok {
			t.Fatalf("expected string item, got %T", item)
		}
		out = append(out, s)
	}
	return out
}

func TestMCP_ErrorsAndLimits(t *testing.T) {
	fx := newMCPTestFixture(t)

	cases := []struct {
		name       string
		body       string
		wantStatus int
		wantCode   int
	}{
		{"malformed json", `{not-json`, http.StatusBadRequest, -32700},
		{"empty body", ``, http.StatusBadRequest, -32700},
		{"invalid version", `{"jsonrpc":"1.0","id":1,"method":"ping"}`, http.StatusBadRequest, -32600},
		{"missing method", `{"jsonrpc":"2.0","id":1}`, http.StatusBadRequest, -32600},
		{"batch array", `[]`, http.StatusBadRequest, -32600},
		{"batch object array", `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, http.StatusBadRequest, -32600},
	}
	for _, tc := range cases {
		w := mcpPostRaw(t, fx.mux, fx.ownerToken, tc.body)
		if w.Code != tc.wantStatus {
			t.Errorf("%s: expected HTTP %d, got %d: %s", tc.name, tc.wantStatus, w.Code, w.Body.String())
			continue
		}
		env := decodeMCPEnvelope(t, w)
		if env.Error == nil || env.Error.Code != tc.wantCode {
			t.Errorf("%s: expected RPC code %d, got %+v", tc.name, tc.wantCode, env.Error)
		}
		if env.JSONRPC != "2.0" {
			t.Errorf("%s: response jsonrpc = %q", tc.name, env.JSONRPC)
		}
	}

	// Unknown method -> -32601 at HTTP 200.
	w := mcpPostRaw(t, fx.mux, fx.ownerToken, `{"jsonrpc":"2.0","id":4,"method":"does/not/exist"}`)
	if w.Code != http.StatusOK {
		t.Errorf("unknown method: expected 200, got %d", w.Code)
	}
	if env := decodeMCPEnvelope(t, w); env.Error == nil || env.Error.Code != -32601 {
		t.Errorf("unknown method: expected -32601, got %+v", env.Error)
	}

	// Unknown tool and missing tool name -> -32602.
	w = mcpPostRaw(t, fx.mux, fx.ownerToken, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"nope"}}`)
	if env := decodeMCPEnvelope(t, w); env.Error == nil || env.Error.Code != -32602 {
		t.Errorf("unknown tool: expected -32602, got %+v", env.Error)
	}
	w = mcpPostRaw(t, fx.mux, fx.ownerToken, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{}}`)
	if env := decodeMCPEnvelope(t, w); env.Error == nil || env.Error.Code != -32602 {
		t.Errorf("missing tool name: expected -32602, got %+v", env.Error)
	}

	// Malformed/unknown/wrong-typed arguments become MCP tool errors (isError).
	for name, args := range map[string]any{
		"string arguments":  "bad",
		"unknown property":  map[string]any{"bogus": true},
		"wrong type limit":  map[string]any{"limit": "ten"},
		"negative limit ok": nil, // handled separately below
	} {
		if args == nil {
			continue
		}
		w := mcpPostJSON(t, fx.mux, fx.ownerToken, map[string]any{
			"jsonrpc": "2.0",
			"id":      7,
			"method":  "tools/call",
			"params":  map[string]any{"name": "list_posts", "arguments": args},
		})
		env := decodeMCPEnvelope(t, w)
		if env.Error != nil {
			t.Fatalf("%s: expected tool error, got RPC error %+v", name, env.Error)
		}
		var toolErr struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := json.Unmarshal(env.Result, &toolErr); err != nil {
			t.Fatalf("%s: decode tool error: %v", name, err)
		}
		if !toolErr.IsError || len(toolErr.Content) == 0 || !strings.Contains(toolErr.Content[0].Text, "invalid tool arguments") {
			t.Errorf("%s: expected invalid tool arguments error, got %+v", name, toolErr)
		}
	}

	// Oversized body -> 413.
	oversized := strings.Repeat(" ", mcpMaxRequestBody+1)
	w = mcpPostRaw(t, fx.mux, fx.ownerToken, oversized)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body: expected 413, got %d", w.Code)
	}
	if env := decodeMCPEnvelope(t, w); env.Error == nil || env.Error.Code != -32600 {
		t.Errorf("oversized body: expected -32600, got %+v", env.Error)
	}

	// A body just under the limit is not rejected for size (JSON parse error).
	under := strings.Repeat(" ", mcpMaxRequestBody-1)
	w = mcpPostRaw(t, fx.mux, fx.ownerToken, under)
	if w.Code != http.StatusBadRequest {
		t.Errorf("under-limit body: expected 400, got %d", w.Code)
	}

	// Notifications without id (even unknown notification methods) -> 202 no body.
	wn := mcpPostRaw(t, fx.mux, fx.ownerToken, `{"jsonrpc":"2.0","method":"notifications/cancelled"}`)
	if wn.Code != http.StatusAccepted || wn.Body.Len() != 0 {
		t.Errorf("notification cancelled: code=%d body=%q", wn.Code, wn.Body.String())
	}
}

func mcpPNGBase64(t *testing.T, transparent bool) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 200, G: 40, B: 20, A: 255})
		}
	}
	if transparent {
		img.SetNRGBA(0, 0, color.NRGBA{R: 0, G: 0, B: 0, A: 0})
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func mcpJPEGBase64(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 10, G: 120, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestMCP_WriteToolsListAndExclusions(t *testing.T) {
	fx := newMCPTestFixture(t)
	w := mcpPostRaw(t, fx.mux, fx.ownerToken, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	env := decodeMCPEnvelope(t, w)
	if env.Error != nil {
		t.Fatalf("tools/list RPC error: %+v", env.Error)
	}
	var list struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(env.Result, &list); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	names := map[string]bool{}
	for _, tool := range list.Tools {
		names[tool.Name] = true
		if tool.Description == "" {
			t.Errorf("tool %s has empty description", tool.Name)
		}
		if tool.InputSchema["type"] != "object" || tool.InputSchema["additionalProperties"] != false {
			t.Errorf("tool %s has invalid schema: %+v", tool.Name, tool.InputSchema)
		}
	}
	want := []string{
		"list_posts", "get_post", "list_tags", "list_favourites", "list_comments", "get_summary",
		"create_comment", "toggle_favourite", "remove_favourite",
		"update_notification_preferences", "register_device", "unregister_device",
		"subscribe_webpush", "unsubscribe_webpush",
		"create_post", "update_post", "delete_post", "replace_post_media",
		"set_post_links", "admin_update_user", "delete_comment",
	}
	for _, name := range want {
		if !names[name] {
			t.Errorf("tools/list missing %s", name)
		}
	}
	forbidden := []string{
		"delete_user", "delete_account", "create_token", "revoke_token", "rotate_token",
		"update_email_settings", "update_notification_settings", "test_notification",
		"generate_vapid", "create_tip", "pay_unlock", "pay_item", "setup", "reset_password",
		"backup", "restore", "test_email",
	}
	for _, name := range forbidden {
		if names[name] {
			t.Errorf("tools/list must not expose %s", name)
		}
	}
	for name := range names {
		lower := strings.ToLower(name)
		for _, bad := range []string{"token", "secret", "password", "vapid", "fcm", "tip", "pay", "email", "backup", "setup"} {
			if strings.Contains(lower, bad) {
				t.Errorf("tool %s looks like an excluded/secret capability", name)
			}
		}
	}
}

func TestMCP_UserWriteTools(t *testing.T) {
	fx := newMCPTestFixture(t)

	// create_comment: owner-scoped, visible posts only, no email leak.
	out, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "create_comment", map[string]any{
		"post_id": fx.publishedID,
		"body":    "mcp comment",
	})
	if isErr {
		t.Fatalf("create_comment: %s", text)
	}
	if mcpNum(out["id"]) <= 0 || out["body"] != "mcp comment" || mcpNum(out["user_id"]) != int(fx.viewerID) || mcpNum(out["post_id"]) != int(fx.publishedID) {
		t.Errorf("unexpected create_comment result: %+v", out)
	}
	if strings.Contains(text, "viewer@example.com") || strings.Contains(text, "username") {
		t.Errorf("create_comment leaked email: %s", text)
	}
	out, isErr, text = callMCPTool(t, fx.mux, fx.viewerToken, "list_comments", map[string]any{"post_id": fx.publishedID})
	if isErr {
		t.Fatalf("list_comments after create: %s", text)
	}
	if mcpNum(out["total"]) != 3 {
		t.Errorf("expected 3 comments after create, got %+v", out)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "create_comment", map[string]any{"post_id": fx.draftID, "body": "nope"}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("comment on draft: expected not found, isErr=%v text=%q", isErr, text)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "create_comment", map[string]any{"post_id": fx.publishedID, "body": "   "}); !isErr || !strings.Contains(text, "body is required") {
		t.Errorf("empty comment body: isErr=%v text=%q", isErr, text)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "create_comment", map[string]any{"post_id": fx.publishedID, "body": "x", "parent_id": 999999}); !isErr || !strings.Contains(text, "parent comment not found") {
		t.Errorf("missing parent: isErr=%v text=%q", isErr, text)
	}
	if _, isErr, _ := callMCPTool(t, fx.mux, fx.viewerToken, "create_comment", map[string]any{"post_id": fx.publishedID, "body": "x", "bogus": true}); !isErr {
		t.Error("create_comment unknown field: expected tool error")
	}
	t.Setenv(mcpEnvTokenVar, "env-secret-token")
	if _, isErr, text := callMCPTool(t, fx.mux, "env-secret-token", "create_comment", map[string]any{"post_id": fx.publishedID, "body": "env"}); !isErr || !strings.Contains(text, "personal API token") {
		t.Errorf("env token create_comment: expected personal-token error, isErr=%v text=%q", isErr, text)
	}
	t.Setenv(mcpEnvTokenVar, "")

	// toggle_favourite / remove_favourite are scoped to the token owner.
	out, isErr, text = callMCPTool(t, fx.mux, fx.viewerToken, "toggle_favourite", map[string]any{"post_id": fx.publishedID})
	if isErr {
		t.Fatalf("toggle_favourite: %s", text)
	}
	if out["favourited"] != true || mcpNum(out["favourite_count"]) != 2 {
		t.Errorf("toggle_favourite on: %+v", out)
	}
	out, isErr, text = callMCPTool(t, fx.mux, fx.viewerToken, "list_favourites", map[string]any{})
	if isErr {
		t.Fatalf("list_favourites after toggle: %s", text)
	}
	if mcpNum(out["total"]) != 2 {
		t.Errorf("viewer should have 2 favourites, got %+v", out)
	}
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "list_favourites", map[string]any{})
	if isErr {
		t.Fatalf("owner list_favourites: %s", text)
	}
	if mcpNum(out["total"]) != 1 {
		t.Errorf("owner favourites must not be affected by viewer toggle: %+v", out)
	}
	out, isErr, text = callMCPTool(t, fx.mux, fx.viewerToken, "toggle_favourite", map[string]any{"post_id": fx.publishedID})
	if isErr {
		t.Fatalf("toggle_favourite off: %s", text)
	}
	if out["favourited"] != false || mcpNum(out["favourite_count"]) != 1 {
		t.Errorf("toggle_favourite off: %+v", out)
	}
	out, isErr, text = callMCPTool(t, fx.mux, fx.viewerToken, "remove_favourite", map[string]any{"post_id": fx.lockedID})
	if isErr {
		t.Fatalf("remove_favourite: %s", text)
	}
	if out["favourited"] != false || mcpNum(out["favourite_count"]) != 0 {
		t.Errorf("remove_favourite: %+v", out)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "toggle_favourite", map[string]any{"post_id": fx.draftID}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("favourite draft: isErr=%v text=%q", isErr, text)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "toggle_favourite", map[string]any{}); !isErr || !strings.Contains(text, "post_id is required") {
		t.Errorf("favourite missing post_id: isErr=%v text=%q", isErr, text)
	}

	// update_notification_preferences: partial update, own user only.
	out, isErr, text = callMCPTool(t, fx.mux, fx.viewerToken, "update_notification_preferences", map[string]any{
		"new_posts": false,
		"push":      false,
	})
	if isErr {
		t.Fatalf("update_notification_preferences: %s", text)
	}
	if out["new_posts"] != false || out["push"] != false || out["email"] != true || mcpNum(out["user_id"]) != int(fx.viewerID) {
		t.Errorf("unexpected prefs: %+v", out)
	}
	prefs, err := db.GetNotificationPrefs(fx.viewerID)
	if err != nil || prefs.NewPosts || prefs.Push || !prefs.Email {
		t.Errorf("stored prefs mismatch: %+v err=%v", prefs, err)
	}
	ownerPrefs, _ := db.GetNotificationPrefs(fx.ownerID)
	if !ownerPrefs.NewPosts || !ownerPrefs.Push || !ownerPrefs.Email {
		t.Errorf("owner prefs must not change: %+v", ownerPrefs)
	}
	out, isErr, text = callMCPTool(t, fx.mux, fx.viewerToken, "update_notification_preferences", map[string]any{"email": false})
	if isErr {
		t.Fatalf("partial prefs update: %s", text)
	}
	if out["new_posts"] != false || out["email"] != false || out["push"] != false {
		t.Errorf("partial update should keep existing values: %+v", out)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "update_notification_preferences", map[string]any{}); !isErr || !strings.Contains(text, "at least one") {
		t.Errorf("empty prefs update: isErr=%v text=%q", isErr, text)
	}
	t.Setenv(mcpEnvTokenVar, "env-secret-token")
	if _, isErr, text := callMCPTool(t, fx.mux, "env-secret-token", "update_notification_preferences", map[string]any{"push": true}); !isErr || !strings.Contains(text, "personal API token") {
		t.Errorf("env token prefs update: isErr=%v text=%q", isErr, text)
	}
	t.Setenv(mcpEnvTokenVar, "")

	// register_device / unregister_device: own tokens only, token never echoed.
	out, isErr, text = callMCPTool(t, fx.mux, fx.viewerToken, "register_device", map[string]any{
		"token":    "viewer-device-token-secret",
		"platform": "android",
	})
	if isErr {
		t.Fatalf("register_device: %s", text)
	}
	if out["ok"] != true || strings.Contains(text, "viewer-device-token-secret") {
		t.Errorf("register_device result leaked token or failed: %+v text=%q", out, text)
	}
	tokens, _ := db.ListDeviceTokens(fx.viewerID)
	if len(tokens) != 1 || tokens[0] != "viewer-device-token-secret" {
		t.Errorf("viewer device tokens: %+v", tokens)
	}
	// Same token registered by owner moves to owner; viewer cannot delete it.
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "register_device", map[string]any{"token": "shared-device-token"}); isErr {
		t.Fatalf("owner register_device: %s", text)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "unregister_device", map[string]any{"token": "shared-device-token"}); isErr {
		t.Fatalf("viewer unregister_device: %s", text)
	}
	ownerTokens, _ := db.ListDeviceTokens(fx.ownerID)
	if len(ownerTokens) != 1 || ownerTokens[0] != "shared-device-token" {
		t.Errorf("viewer unregister must not remove owner's device token: %+v", ownerTokens)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "unregister_device", map[string]any{"token": "shared-device-token"}); isErr {
		t.Fatalf("owner unregister_device: %s", text)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "register_device", map[string]any{"token": "  "}); !isErr || !strings.Contains(text, "token is required") {
		t.Errorf("register empty device token: isErr=%v text=%q", isErr, text)
	}
	t.Setenv(mcpEnvTokenVar, "env-secret-token")
	if _, isErr, text := callMCPTool(t, fx.mux, "env-secret-token", "register_device", map[string]any{"token": "env-device"}); !isErr || !strings.Contains(text, "personal API token") {
		t.Errorf("env token register_device: isErr=%v text=%q", isErr, text)
	}
	t.Setenv(mcpEnvTokenVar, "")

	// subscribe_webpush / unsubscribe_webpush: own endpoints only, keys never echoed.
	out, isErr, text = callMCPTool(t, fx.mux, fx.viewerToken, "subscribe_webpush", map[string]any{
		"endpoint": "https://push.example/viewer",
		"p256dh":   "viewer-p256dh-secret",
		"auth":     "viewer-auth-secret",
	})
	if isErr {
		t.Fatalf("subscribe_webpush: %s", text)
	}
	if out["ok"] != true || strings.Contains(text, "push.example") || strings.Contains(text, "viewer-p256dh-secret") || strings.Contains(text, "viewer-auth-secret") {
		t.Errorf("subscribe_webpush leaked subscription data: %+v text=%q", out, text)
	}
	subs, _ := db.ListWebPushSubscriptions(fx.viewerID)
	if len(subs) != 1 || subs[0].Endpoint != "https://push.example/viewer" {
		t.Errorf("viewer subscriptions: %+v", subs)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "subscribe_webpush", map[string]any{
		"endpoint": "https://push.example/shared",
		"p256dh":   "owner-p256dh",
		"auth":     "owner-auth",
	}); isErr {
		t.Fatalf("owner subscribe_webpush: %s", text)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "unsubscribe_webpush", map[string]any{"endpoint": "https://push.example/shared"}); isErr {
		t.Fatalf("viewer unsubscribe_webpush: %s", text)
	}
	ownerSubs, _ := db.ListWebPushSubscriptions(fx.ownerID)
	if len(ownerSubs) != 1 || ownerSubs[0].Endpoint != "https://push.example/shared" {
		t.Errorf("viewer unsubscribe must not remove owner's subscription: %+v", ownerSubs)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "unsubscribe_webpush", map[string]any{"endpoint": "https://push.example/shared"}); isErr {
		t.Fatalf("owner unsubscribe_webpush: %s", text)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "subscribe_webpush", map[string]any{"endpoint": "https://push.example/x", "p256dh": "k"}); !isErr || !strings.Contains(text, "endpoint, p256dh and auth are required") {
		t.Errorf("subscribe missing auth: isErr=%v text=%q", isErr, text)
	}
	t.Setenv(mcpEnvTokenVar, "env-secret-token")
	if _, isErr, text := callMCPTool(t, fx.mux, "env-secret-token", "subscribe_webpush", map[string]any{"endpoint": "https://push.example/env", "p256dh": "k", "auth": "a"}); !isErr || !strings.Contains(text, "personal API token") {
		t.Errorf("env token subscribe_webpush: isErr=%v text=%q", isErr, text)
	}
	t.Setenv(mcpEnvTokenVar, "")
}

func TestMCP_AdminWriteTools(t *testing.T) {
	fx := newMCPTestFixture(t)
	allPosts := func() int {
		n, err := db.CountPosts(&db.PostFilter{IncludeUnpublished: true})
		if err != nil {
			t.Fatalf("count posts: %v", err)
		}
		return n
	}
	initialPosts := allPosts()

	// Non-admin cannot create a post, and nothing is written.
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "create_post", map[string]any{
		"file_content_base64": mcpPNGBase64(t, false),
		"filename":            "viewer.png",
		"title":               "Viewer Upload",
	}); !isErr || !strings.Contains(text, "admin access required") {
		t.Errorf("viewer create_post: isErr=%v text=%q", isErr, text)
	}
	if got := allPosts(); got != initialPosts {
		t.Errorf("viewer create_post must not create a post: got %d want %d", got, initialPosts)
	}

	// Admin create_post round trip with media, tags, recipe and status.
	out, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "create_post", map[string]any{
		"file_content_base64": mcpPNGBase64(t, false),
		"filename":            "mcp-upload.png",
		"title":               "MCP Upload",
		"description":         "created over mcp",
		"locked":              false,
		"tags":                []string{"mcp", "new"},
		"recipe": map[string]any{
			"ingredients":  []string{"salt", "pepper"},
			"steps":        []string{"mix"},
			"servings":     2,
			"prep_minutes": 3,
			"cook_minutes": 4,
		},
		"status": "published",
	})
	if isErr {
		t.Fatalf("create_post: %s", text)
	}
	createdID := int64(mcpNum(out["id"]))
	if createdID <= 0 || out["title"] != "MCP Upload" || out["media_type"] != "photo" || out["processing"] != true {
		t.Errorf("unexpected create_post result: %+v", out)
	}
	if strings.Contains(text, fx.ownerToken) || strings.Contains(text, "owner@example.com") {
		t.Errorf("create_post leaked sensitive data: %s", text)
	}
	ProcessWG.Wait()
	post, err := db.GetPost(createdID)
	if err != nil {
		t.Fatalf("get created post: %v", err)
	}
	if post.Title != "MCP Upload" || post.Description != "created over mcp" || post.Status != db.PostStatusPublished || post.Locked {
		t.Errorf("stored post mismatch: %+v", post)
	}
	if len(post.Tags) != 2 || len(post.Recipe.Ingredients) != 2 || len(post.Recipe.Steps) != 1 || post.Recipe.Servings != 2 {
		t.Errorf("stored post tags/recipe mismatch: %+v", post)
	}
	if post.Filename == "" || post.Processing {
		t.Errorf("expected processed media filename: %+v", post)
	}
	if _, err := os.Stat(filepath.Join(uploadDir, post.Filename)); err != nil {
		t.Errorf("processed media file missing: %v", err)
	}
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "get_post", map[string]any{"id": createdID})
	if isErr {
		t.Fatalf("get_post created: %s", text)
	}
	if out["title"] != "MCP Upload" || out["status"] != "published" {
		t.Errorf("get_post created mismatch: %+v", out)
	}

	// create_post validation errors do not create posts.
	for name, args := range map[string]map[string]any{
		"missing file":  {"filename": "x.png"},
		"bad base64":    {"file_content_base64": "not-base64!", "filename": "x.png"},
		"path filename": {"file_content_base64": mcpPNGBase64(t, false), "filename": "../evil.png"},
		"bad status":    {"file_content_base64": mcpPNGBase64(t, false), "filename": "x.png", "status": "archived"},
		"bad recipe":    {"file_content_base64": mcpPNGBase64(t, false), "filename": "x.png", "recipe": map[string]any{"servings": -1}},
		"bad extension": {"file_content_base64": mcpPNGBase64(t, false), "filename": "x.txt"},
		"too many tags": {"file_content_base64": mcpPNGBase64(t, false), "filename": "x.png", "tags": make([]string, db.MaxTagsPerPost+1)},
		"bad schedule":  {"file_content_base64": mcpPNGBase64(t, false), "filename": "x.png", "scheduled_at": "not-a-date"},
		"unknown field": {"file_content_base64": mcpPNGBase64(t, false), "filename": "x.png", "bogus": 1},
	} {
		if _, isErr, _ := callMCPTool(t, fx.mux, fx.ownerToken, "create_post", args); !isErr {
			t.Errorf("create_post %s: expected tool error", name)
		}
	}
	if got := allPosts(); got != initialPosts+1 {
		t.Errorf("failed create_post calls must not create posts: got %d want %d", got, initialPosts+1)
	}

	// update_post: admin round trip, validation, role boundary.
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "update_post", map[string]any{"id": createdID, "title": "Hacked"}); !isErr || !strings.Contains(text, "admin access required") {
		t.Errorf("viewer update_post: isErr=%v text=%q", isErr, text)
	}
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "update_post", map[string]any{
		"id":          createdID,
		"title":       "MCP Updated",
		"description": "updated over mcp",
		"locked":      true,
		"tags":        []string{"updated"},
		"status":      "draft",
		"recipe": map[string]any{
			"ingredients": []string{"new ingredient"},
			"steps":       []string{"new step"},
		},
	})
	if isErr {
		t.Fatalf("update_post: %s", text)
	}
	if out["title"] != "MCP Updated" || out["description"] != "updated over mcp" || out["locked"] != true || out["status"] != "draft" {
		t.Errorf("update_post result mismatch: %+v", out)
	}
	post, _ = db.GetPost(createdID)
	if post.Title != "MCP Updated" || len(post.Tags) != 1 || post.Tags[0] != "updated" || len(post.Recipe.Ingredients) != 1 {
		t.Errorf("stored updated post mismatch: %+v", post)
	}
	// Draft is hidden from personal token reads, visible to env full-data token.
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "get_post", map[string]any{"id": createdID}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("draft post via personal token: isErr=%v text=%q", isErr, text)
	}
	t.Setenv(mcpEnvTokenVar, "env-secret-token")
	out, isErr, text = callMCPTool(t, fx.mux, "env-secret-token", "get_post", map[string]any{"id": createdID})
	if isErr {
		t.Fatalf("env get_post draft: %s", text)
	}
	if out["title"] != "MCP Updated" || out["status"] != "draft" {
		t.Errorf("env get_post draft mismatch: %+v", out)
	}
	// Env token may use admin-scoped writes.
	out, isErr, text = callMCPTool(t, fx.mux, "env-secret-token", "update_post", map[string]any{
		"id":     createdID,
		"status": "published",
		"locked": false,
	})
	if isErr {
		t.Fatalf("env update_post: %s", text)
	}
	if out["status"] != "published" || out["locked"] != false {
		t.Errorf("env update_post mismatch: %+v", out)
	}
	t.Setenv(mcpEnvTokenVar, "")
	for name, args := range map[string]map[string]any{
		"no fields":     {"id": createdID},
		"empty title":   {"id": createdID, "title": "   "},
		"bad status":    {"id": createdID, "status": "archived"},
		"bad schedule":  {"id": createdID, "scheduled_at": "nope"},
		"bad recipe":    {"id": createdID, "recipe": map[string]any{"servings": -1}},
		"too many tags": {"id": createdID, "tags": make([]string, db.MaxTagsPerPost+1)},
		"missing id":    {"title": "x"},
		"unknown post":  {"id": 999999, "title": "x"},
	} {
		if _, isErr, _ := callMCPTool(t, fx.mux, fx.ownerToken, "update_post", args); !isErr {
			t.Errorf("update_post %s: expected tool error", name)
		}
	}

	// replace_post_media: admin replaces jpg with transparent png.
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "create_post", map[string]any{
		"file_content_base64": mcpJPEGBase64(t),
		"filename":            "replace.jpg",
		"title":               "Replace Me",
	})
	if isErr {
		t.Fatalf("create_post for replace: %s", text)
	}
	replaceID := int64(mcpNum(out["id"]))
	ProcessWG.Wait()
	before, _ := db.GetPost(replaceID)
	if before.Filename != fmt.Sprintf("%d.jpg", replaceID) {
		t.Errorf("expected initial jpg filename, got %q", before.Filename)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "replace_post_media", map[string]any{
		"id":                  replaceID,
		"file_content_base64": mcpPNGBase64(t, true),
		"filename":            "new.png",
	}); !isErr || !strings.Contains(text, "admin access required") {
		t.Errorf("viewer replace_post_media: isErr=%v text=%q", isErr, text)
	}
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "replace_post_media", map[string]any{
		"id":                  replaceID,
		"file_content_base64": mcpPNGBase64(t, true),
		"filename":            "new.png",
	})
	if isErr {
		t.Fatalf("replace_post_media: %s", text)
	}
	if mcpNum(out["id"]) != int(replaceID) || out["filename"] != fmt.Sprintf("%d.png", replaceID) {
		t.Errorf("replace_post_media result mismatch: %+v", out)
	}
	after, _ := db.GetPost(replaceID)
	if after.Filename != fmt.Sprintf("%d.png", replaceID) {
		t.Errorf("stored filename after replace = %q", after.Filename)
	}
	if _, isErr, _ := callMCPTool(t, fx.mux, fx.ownerToken, "replace_post_media", map[string]any{
		"id":                  999999,
		"file_content_base64": mcpPNGBase64(t, true),
		"filename":            "new.png",
	}); !isErr {
		t.Error("replace_post_media unknown post: expected tool error")
	}
	if _, isErr, _ := callMCPTool(t, fx.mux, fx.ownerToken, "replace_post_media", map[string]any{
		"id":       replaceID,
		"filename": "new.png",
	}); !isErr {
		t.Error("replace_post_media missing file: expected tool error")
	}

	// set_post_links: admin sets and clears links.
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "set_post_links", map[string]any{"id": createdID, "linked_ids": []int64{fx.lockedID}}); !isErr || !strings.Contains(text, "admin access required") {
		t.Errorf("viewer set_post_links: isErr=%v text=%q", isErr, text)
	}
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "set_post_links", map[string]any{"id": createdID, "linked_ids": []int64{fx.lockedID}})
	if isErr {
		t.Fatalf("set_post_links: %s", text)
	}
	if mcpNum(out["post_id"]) != int(createdID) || len(mcpMapSlice(t, out["links"])) != 1 {
		t.Errorf("set_post_links result mismatch: %+v", out)
	}
	t.Setenv(mcpEnvTokenVar, "env-secret-token")
	out, isErr, text = callMCPTool(t, fx.mux, "env-secret-token", "get_post", map[string]any{"id": createdID})
	if isErr {
		t.Fatalf("get_post linked: %s", text)
	}
	linked := mcpMapSlice(t, out["linked_posts"])
	if len(linked) != 1 || mcpNum(linked[0]["linked_post_id"]) != int(fx.lockedID) {
		t.Errorf("linked_posts mismatch: %+v", linked)
	}
	t.Setenv(mcpEnvTokenVar, "")
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "set_post_links", map[string]any{"id": createdID, "linked_ids": []int64{}})
	if isErr {
		t.Fatalf("clear set_post_links: %s", text)
	}
	if len(mcpMapSlice(t, out["links"])) != 0 {
		t.Errorf("clear links result mismatch: %+v", out)
	}
	for name, args := range map[string]map[string]any{
		"missing linked_ids": {"id": createdID},
		"self link":          {"id": createdID, "linked_ids": []int64{createdID}},
		"duplicate":          {"id": createdID, "linked_ids": []int64{fx.lockedID, fx.lockedID}},
		"unknown linked":     {"id": createdID, "linked_ids": []int64{999999}},
		"unknown post":       {"id": 999999, "linked_ids": []int64{fx.lockedID}},
	} {
		if _, isErr, _ := callMCPTool(t, fx.mux, fx.ownerToken, "set_post_links", args); !isErr {
			t.Errorf("set_post_links %s: expected tool error", name)
		}
	}

	// admin_update_user: admin only, no user deletion, no password hash leak.
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "admin_update_user", map[string]any{"id": fx.viewerID, "paid": true}); !isErr || !strings.Contains(text, "admin access required") {
		t.Errorf("viewer admin_update_user: isErr=%v text=%q", isErr, text)
	}
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "admin_update_user", map[string]any{"id": fx.viewerID, "paid": true})
	if isErr {
		t.Fatalf("admin_update_user paid: %s", text)
	}
	if out["paid"] != true || mcpNum(out["id"]) != int(fx.viewerID) {
		t.Errorf("admin_update_user paid mismatch: %+v", out)
	}
	if strings.Contains(text, "password") || strings.Contains(text, "hash") {
		t.Errorf("admin_update_user leaked password fields: %s", text)
	}
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "admin_update_user", map[string]any{"id": fx.viewerID, "role": "admin"})
	if isErr {
		t.Fatalf("admin_update_user role: %s", text)
	}
	if out["role"] != "admin" {
		t.Errorf("admin_update_user role mismatch: %+v", out)
	}
	if u, _ := db.GetUserByID(fx.viewerID); u.Role != "admin" || !u.Paid {
		t.Errorf("stored user mismatch: %+v", u)
	}
	// Restore viewer to normal before testing last-admin protection.
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "admin_update_user", map[string]any{"id": fx.viewerID, "role": "normal", "paid": false}); isErr {
		t.Fatalf("restore viewer: %s", text)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "admin_update_user", map[string]any{"id": fx.ownerID, "role": "normal"}); !isErr || !strings.Contains(text, "last admin") {
		t.Errorf("demote last admin: isErr=%v text=%q", isErr, text)
	}
	for name, args := range map[string]map[string]any{
		"no fields":     {"id": fx.viewerID},
		"bad role":      {"id": fx.viewerID, "role": "superuser"},
		"unknown user":  {"id": 999999, "paid": true},
		"missing id":    {"paid": true},
		"unknown field": {"id": fx.viewerID, "paid": true, "bogus": 1},
	} {
		if _, isErr, _ := callMCPTool(t, fx.mux, fx.ownerToken, "admin_update_user", args); !isErr {
			t.Errorf("admin_update_user %s: expected tool error", name)
		}
	}

	// delete_comment: admin only, visible via list_comments.
	out, isErr, text = callMCPTool(t, fx.mux, fx.viewerToken, "create_comment", map[string]any{"post_id": fx.publishedID, "body": "to delete"})
	if isErr {
		t.Fatalf("create comment for delete: %s", text)
	}
	commentID := int64(mcpNum(out["id"]))
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "delete_comment", map[string]any{"id": commentID}); !isErr || !strings.Contains(text, "admin access required") {
		t.Errorf("viewer delete_comment: isErr=%v text=%q", isErr, text)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "delete_comment", map[string]any{"id": commentID}); isErr {
		t.Fatalf("delete_comment: %s", text)
	}
	out, isErr, text = callMCPTool(t, fx.mux, fx.ownerToken, "list_comments", map[string]any{"post_id": fx.publishedID})
	if isErr {
		t.Fatalf("list_comments after delete: %s", text)
	}
	if mcpNum(out["total"]) != 2 {
		t.Errorf("expected 2 comments after delete, got %+v", out)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "delete_comment", map[string]any{"id": 999999}); !isErr || !strings.Contains(text, "comment not found") {
		t.Errorf("delete_comment unknown: isErr=%v text=%q", isErr, text)
	}

	// delete_post: admin only, removes post and media, visible via read tool.
	if _, isErr, text := callMCPTool(t, fx.mux, fx.viewerToken, "delete_post", map[string]any{"id": replaceID}); !isErr || !strings.Contains(text, "admin access required") {
		t.Errorf("viewer delete_post: isErr=%v text=%q", isErr, text)
	}
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "delete_post", map[string]any{"id": replaceID}); isErr {
		t.Fatalf("delete_post: %s", text)
	}
	if _, err := db.GetPost(replaceID); err == nil {
		t.Error("deleted post still exists in db")
	}
	t.Setenv(mcpEnvTokenVar, "env-secret-token")
	if _, isErr, text := callMCPTool(t, fx.mux, "env-secret-token", "get_post", map[string]any{"id": replaceID}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("get_post after delete: isErr=%v text=%q", isErr, text)
	}
	t.Setenv(mcpEnvTokenVar, "")
	if _, isErr, text := callMCPTool(t, fx.mux, fx.ownerToken, "delete_post", map[string]any{"id": 999999}); !isErr || !strings.Contains(text, "post not found") {
		t.Errorf("delete_post unknown: isErr=%v text=%q", isErr, text)
	}
}
