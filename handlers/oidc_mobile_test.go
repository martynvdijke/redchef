package handlers

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"redchef/db"
)

// fakeOIDCProvider is a minimal OIDC provider used to exercise the mobile
// system-browser handoff without an external identity provider.
type fakeOIDCProvider struct {
	server   *httptest.Server
	key      *rsa.PrivateKey
	clientID string
	mu       sync.Mutex
	nonces   map[string]string
}

func newFakeOIDCProvider(t *testing.T) *fakeOIDCProvider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	f := &fakeOIDCProvider{key: key, clientID: "redchef", nonces: map[string]string{}}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.server.Close)
	return f
}

func fakeB64URL(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

func (f *fakeOIDCProvider) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                f.server.URL,
			"authorization_endpoint":                f.server.URL + "/authorize",
			"token_endpoint":                        f.server.URL + "/token",
			"jwks_uri":                              f.server.URL + "/keys",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
			"scopes_supported":                      []string{"openid", "email", "profile", "groups"},
		})
	case "/keys":
		e := big.NewInt(int64(f.key.PublicKey.E)).Bytes()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA",
				"kid": "test",
				"use": "sig",
				"alg": "RS256",
				"n":   fakeB64URL(f.key.PublicKey.N.Bytes()),
				"e":   fakeB64URL(e),
			}},
		})
	case "/authorize":
		q := r.URL.Query()
		code, _ := oidcRandHex(8)
		f.mu.Lock()
		f.nonces[code] = q.Get("nonce")
		f.mu.Unlock()
		redirect, err := url.Parse(q.Get("redirect_uri"))
		if err != nil {
			http.Error(w, "bad redirect", http.StatusBadRequest)
			return
		}
		rq := redirect.Query()
		rq.Set("code", code)
		rq.Set("state", q.Get("state"))
		redirect.RawQuery = rq.Encode()
		http.Redirect(w, r, redirect.String(), http.StatusFound)
	case "/token":
		_ = r.ParseForm()
		code := r.PostForm.Get("code")
		f.mu.Lock()
		nonce := f.nonces[code]
		f.mu.Unlock()
		now := time.Now()
		claims := map[string]any{
			"iss":                f.server.URL,
			"sub":                "mobile-sub",
			"aud":                f.clientID,
			"exp":                now.Add(5 * time.Minute).Unix(),
			"iat":                now.Unix(),
			"nonce":              nonce,
			"email":              "oidc-mobile@example.com",
			"email_verified":     true,
			"name":               "OIDC Mobile",
			"preferred_username": "oidc_mobile",
			"groups":             []string{"community"},
		}
		header := fakeB64URL([]byte(`{"alg":"RS256","typ":"JWT","kid":"test"}`))
		payload, _ := json.Marshal(claims)
		signingInput := header + "." + fakeB64URL(payload)
		sum := sha256.Sum256([]byte(signingInput))
		sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
		if err != nil {
			http.Error(w, "sign", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "access-token",
			"token_type":   "Bearer",
			"expires_in":   300,
			"id_token":     signingInput + "." + fakeB64URL(sig),
		})
	case "/logout":
		w.WriteHeader(http.StatusOK)
	default:
		http.NotFound(w, r)
	}
}

func TestMobileOIDCFlowEndToEnd(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()

	fake := newFakeOIDCProvider(t)
	t.Setenv("OIDC_ENABLED", "true")
	t.Setenv("OIDC_ISSUER_URL", fake.server.URL)
	t.Setenv("OIDC_CLIENT_ID", fake.clientID)
	t.Setenv("OIDC_CLIENT_SECRET", "secret")
	t.Setenv("OIDC_REDIRECT_URL", "http://redchef.local/api/auth/oidc/callback")

	// Start the mobile browser flow.
	loginReq := httptest.NewRequest(http.MethodGet, "/api/auth/oidc/login?mobile=1", nil)
	loginW := httptest.NewRecorder()
	OIDCLogin(loginW, loginReq)
	if loginW.Code != http.StatusFound {
		t.Fatalf("login status %d: %s", loginW.Code, loginW.Body.String())
	}
	authorizeURL := loginW.Header().Get("Location")
	if !strings.HasPrefix(authorizeURL, fake.server.URL+"/authorize") {
		t.Fatalf("authorize location %q", authorizeURL)
	}
	loginCookies := loginW.Result().Cookies()
	byName := map[string]*http.Cookie{}
	for _, c := range loginCookies {
		byName[c.Name] = c
	}
	for _, name := range []string{"oidc_state", "oidc_nonce", "oidc_verifier"} {
		if c := byName[name]; c == nil || c.Value == "" || c.MaxAge != 300 {
			t.Errorf("%s cookie = %+v, want value non-empty MaxAge 300", name, c)
		}
	}
	mobileCookie := byName["oidc_mobile"]
	if mobileCookie == nil || mobileCookie.Value != "1" || mobileCookie.MaxAge != 600 ||
		!mobileCookie.HttpOnly || mobileCookie.SameSite != http.SameSiteLaxMode || mobileCookie.Path != "/" {
		t.Errorf("oidc_mobile cookie = %+v, want value=1 MaxAge=600 HttpOnly Lax Path=/", mobileCookie)
	}

	// IdP redirects back to the web callback with a code.
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	idpResp, err := noRedirect.Get(authorizeURL)
	if err != nil {
		t.Fatalf("authorize request: %v", err)
	}
	idpResp.Body.Close()
	callbackURL := idpResp.Header.Get("Location")
	callback, err := url.Parse(callbackURL)
	if err != nil || callback.Query().Get("code") == "" {
		t.Fatalf("callback location %q: %v", callbackURL, err)
	}

	cbReq := httptest.NewRequest(http.MethodGet, callback.RequestURI(), nil)
	for _, c := range loginCookies {
		cbReq.AddCookie(c)
	}
	cbW := httptest.NewRecorder()
	OIDCCallback(cbW, cbReq)
	if cbW.Code != http.StatusFound {
		t.Fatalf("callback status %d: %s", cbW.Code, cbW.Body.String())
	}
	appRedirect := cbW.Header().Get("Location")
	appURL, err := url.Parse(appRedirect)
	if err != nil || appURL.Scheme != "redchef" || appURL.Host != "auth" {
		t.Fatalf("app redirect %q: %v", appRedirect, err)
	}
	handoff := appURL.Query().Get("code")
	if handoff == "" {
		t.Fatalf("missing handoff code in %q", appRedirect)
	}
	// Callback must clear every OIDC cookie.
	cleared := map[string]bool{}
	for _, c := range cbW.Result().Cookies() {
		if strings.HasPrefix(c.Name, "oidc_") && c.Value == "" && c.MaxAge < 0 {
			cleared[c.Name] = true
		}
	}
	for _, name := range []string{"oidc_state", "oidc_nonce", "oidc_verifier", "oidc_mobile"} {
		if !cleared[name] {
			t.Errorf("callback did not clear %s", name)
		}
	}
	// Mobile callback must not create a browser session before exchange.
	var sessionCount int
	db.DB.QueryRow("SELECT COUNT(*) FROM user_sessions").Scan(&sessionCount)
	if sessionCount != 0 {
		t.Fatalf("mobile callback created %d browser sessions, want 0", sessionCount)
	}

	// Exchange hands the app a normal session token.
	exchangeW := postMobileExchange(handoff)
	if exchangeW.Code != http.StatusOK {
		t.Fatalf("exchange status %d: %s", exchangeW.Code, exchangeW.Body.String())
	}
	var payload struct {
		Session string `json:"session"`
	}
	if err := json.NewDecoder(exchangeW.Body).Decode(&payload); err != nil {
		t.Fatalf("decode exchange: %v", err)
	}
	if payload.Session == "" {
		t.Fatal("exchange response missing session")
	}
	session, err := db.GetUserSession(payload.Session)
	if err != nil {
		t.Fatalf("exchange session lookup: %v", err)
	}
	user, err := db.GetUserByID(session.UserID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if user.Email != "oidc-mobile@example.com" {
		t.Errorf("linked user email = %q", user.Email)
	}
	var authMethod, oidcSub string
	if err := db.DB.QueryRow("SELECT auth_method, oidc_sub FROM user_sessions WHERE token = ?", payload.Session).Scan(&authMethod, &oidcSub); err != nil {
		t.Fatal(err)
	}
	wantSub := fake.server.URL + "|mobile-sub"
	if authMethod != "oidc" || oidcSub != wantSub {
		t.Errorf("session auth_method=%q oidc_sub=%q, want oidc/%q", authMethod, oidcSub, wantSub)
	}

	// The handoff code is single use.
	replay := postMobileExchange(handoff)
	if replay.Code != http.StatusBadRequest {
		t.Fatalf("replay status %d, want 400", replay.Code)
	}
}

func TestMobileOIDCCallbackErrorsRedirectToApp(t *testing.T) {
	cleanup := setupHandlerTest(t)
	defer cleanup()
	t.Setenv("OIDC_ENABLED", "true")
	t.Setenv("OIDC_ISSUER_URL", "https://idp.example")
	t.Setenv("OIDC_CLIENT_ID", "redchef")
	t.Setenv("OIDC_CLIENT_SECRET", "secret")
	t.Setenv("OIDC_REDIRECT_URL", "http://redchef.local/api/auth/oidc/callback")

	// Missing state cookies with mobile flag -> app error redirect.
	req := httptest.NewRequest(http.MethodGet, "/api/auth/oidc/callback?state=foo&code=bar", nil)
	req.AddCookie(&http.Cookie{Name: "oidc_mobile", Value: "1"})
	w := httptest.NewRecorder()
	OIDCCallback(w, req)
	if w.Code != http.StatusFound {
		t.Fatalf("status %d", w.Code)
	}
	if loc := w.Header().Get("Location"); loc != "redchef://auth?error=oidc_expired" {
		t.Errorf("mobile missing-cookie redirect = %q", loc)
	}
	clearedMobile := false
	for _, c := range w.Result().Cookies() {
		if c.Name == "oidc_mobile" && c.Value == "" && c.MaxAge < 0 {
			clearedMobile = true
		}
	}
	if !clearedMobile {
		t.Error("mobile error path did not clear oidc_mobile")
	}

	// State mismatch with mobile flag -> app error redirect + clear cookies.
	req = httptest.NewRequest(http.MethodGet, "/api/auth/oidc/callback?state=wrong&code=bar", nil)
	req.AddCookie(&http.Cookie{Name: "oidc_state", Value: "correct-state"})
	req.AddCookie(&http.Cookie{Name: "oidc_nonce", Value: "nonce"})
	req.AddCookie(&http.Cookie{Name: "oidc_verifier", Value: "verifier"})
	req.AddCookie(&http.Cookie{Name: "oidc_mobile", Value: "1"})
	w = httptest.NewRecorder()
	OIDCCallback(w, req)
	if loc := w.Header().Get("Location"); loc != "redchef://auth?error=oidc_state" {
		t.Errorf("mobile state redirect = %q", loc)
	}

	// Without the mobile cookie behavior stays on the web redirect.
	req = httptest.NewRequest(http.MethodGet, "/api/auth/oidc/callback?state=foo&code=bar", nil)
	w = httptest.NewRecorder()
	OIDCCallback(w, req)
	if loc := w.Header().Get("Location"); loc != "/?error=oidc_expired" {
		t.Errorf("web error redirect = %q", loc)
	}
}
