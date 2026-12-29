package main

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"redchef/db"
	"redchef/handlers"
)

var staticHandler http.Handler

//go:embed static/*
var staticFiles embed.FS

var Version = "1.38.0"

func main() {
	port := getEnv("PORT", "8080")
	dbPath := getEnv("DB_PATH", "/db/redchef.db")

	if err := db.Init(dbPath); err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}

	// Seed or repair the shared demo account when the feature is enabled.
	// Failures are logged inside the handler and never block startup.
	handlers.EnsureDemoUser()

	mux := http.NewServeMux()

	// Static file server for uploads
	uploadDir := getEnv("UPLOAD_DIR", "/app/media")
	uploadFS := http.FileServer(http.Dir(uploadDir))
	mux.Handle("GET /uploads/", http.StripPrefix("/uploads/", uploadFS))

	// Setup (first-run, no auth)
	mux.HandleFunc("POST /api/setup", handlers.Setup)
	mux.HandleFunc("GET /api/setup/status", handlers.SetupStatus)

	// Auth API (public)
	mux.HandleFunc("POST /api/auth/register", handlers.Register)
	mux.HandleFunc("POST /api/auth/login", handlers.Login)
	mux.HandleFunc("POST /api/auth/logout", handlers.Logout)
	mux.HandleFunc("POST /api/auth/forgot", handlers.ForgotPassword)
	mux.HandleFunc("POST /api/auth/reset", handlers.ResetPassword)
	mux.HandleFunc("GET /api/auth/config", handlers.DemoConfigHandler)
	mux.Handle("GET /api/auth/me", handlers.AuthMiddleware(http.HandlerFunc(handlers.Me)))
	mux.HandleFunc("GET /api/auth/oidc/status", handlers.OIDCStatus)
	mux.HandleFunc("GET /api/auth/oidc/login", handlers.OIDCLogin)
	mux.HandleFunc("GET /api/auth/oidc/callback", handlers.OIDCCallback)
	mux.HandleFunc("GET /api/auth/oidc/logout", handlers.OIDCLogout)
	mux.HandleFunc("POST /api/auth/mobile/exchange", handlers.MobileExchange)

	// Device pairing login: public JSON endpoints for the TV/device, plus the
	// signed-in browser approval page. Registered before the SPA fallback.
	mux.HandleFunc("POST /auth/device/start", handlers.DeviceStart)
	mux.HandleFunc("POST /auth/device/poll", handlers.DevicePoll)
	mux.Handle("GET /auth/device", handlers.AuthMiddleware(http.HandlerFunc(handlers.DeviceApprovalPage)))
	mux.Handle("POST /auth/device/approve", handlers.AuthMiddleware(http.HandlerFunc(handlers.DeviceApprove)))
	mux.Handle("POST /auth/device/deny", handlers.AuthMiddleware(http.HandlerFunc(handlers.DeviceDeny)))

	// Public legal pages — reachable without a session so store reviewers,
	// prospective users and people locked out of an account can read them.
	mux.HandleFunc("GET /privacy", handlers.PrivacyPage)
	mux.HandleFunc("GET /terms", handlers.TermsPage)
	// Public deletion URL required by Google Play: reachable without a session.
	// The POST handler is the web pathway for people who cannot sign in.
	// AuthMiddleware does not require a session; it only resolves one when
	// present so the page can offer the signed-in deletion form.
	mux.Handle("GET /account/delete", handlers.AuthMiddleware(http.HandlerFunc(handlers.AccountDeletePage)))
	mux.Handle("POST /account/delete", handlers.AuthMiddleware(http.HandlerFunc(handlers.RequestAccountDeletion)))

	// Self-service account export and deletion.
	mux.Handle("GET /api/me/export", handlers.AuthMiddleware(handlers.RequireAuth(http.HandlerFunc(handlers.ExportMe))))
	mux.Handle("DELETE /api/me", handlers.AuthMiddleware(handlers.RequireAuth(http.HandlerFunc(handlers.DeleteMe))))
	mux.Handle("POST /settings/account/delete", handlers.AuthMiddleware(handlers.RequireAuth(http.HandlerFunc(handlers.SettingsDeleteAccount))))

	// Paywall API (session only — API tokens are for the public API, not in-app actions)
	payMux := http.NewServeMux()
	payMux.HandleFunc("POST /api/pay/unlock", handlers.PayUnlock)
	payMux.HandleFunc("POST /api/pay/item", handlers.PayItem)
	mux.Handle("POST /api/pay/", handlers.AuthMiddleware(handlers.RequireAuth(payMux)))

	// DAS / RSS feed (public, no auth required) — title, message and image per post
	mux.HandleFunc("GET /feed.xml", handlers.Feed)
	mux.HandleFunc("GET /rss.xml", handlers.Feed)
	mux.HandleFunc("GET /api/feed", handlers.Feed)
	mux.HandleFunc("GET /feed", handlers.Feed)

	// Public runtime telemetry config for mobile clients (no auth required).
	mux.HandleFunc("GET /api/otel-settings", handlers.PublicGetOtelSettings)

	// Notification feature switches + VAPID public key (public, no secrets).
	mux.HandleFunc("GET /api/notifications/config", handlers.GetNotificationConfig)

	// Authenticated notification endpoints: preferences, SSE stream and
	// device/web-push subscription management.
	notifMux := http.NewServeMux()
	notifMux.HandleFunc("GET /api/notifications/preferences", handlers.GetNotificationPreferences)
	notifMux.HandleFunc("PUT /api/notifications/preferences", handlers.UpdateNotificationPreferences)
	notifMux.HandleFunc("GET /api/notifications/stream", handlers.NotificationStream)
	notifMux.HandleFunc("POST /api/notifications/devices", handlers.RegisterDeviceToken)
	notifMux.HandleFunc("DELETE /api/notifications/devices", handlers.UnregisterDeviceToken)
	notifMux.HandleFunc("POST /api/notifications/web-push", handlers.SubscribeWebPush)
	notifMux.HandleFunc("DELETE /api/notifications/web-push", handlers.UnsubscribeWebPush)
	mux.Handle("GET /api/notifications/", handlers.AuthMiddleware(handlers.RequireAuth(notifMux)))
	mux.Handle("POST /api/notifications/", handlers.AuthMiddleware(handlers.RequireAuth(notifMux)))
	mux.Handle("PUT /api/notifications/", handlers.AuthMiddleware(handlers.RequireAuth(notifMux)))
	mux.Handle("DELETE /api/notifications/", handlers.AuthMiddleware(handlers.RequireAuth(notifMux)))

	// Read-only MCP server (Streamable HTTP, JSON-RPC 2.0) at POST /api/mcp.
	// Bearer-only: a personal API token (rc_...) or the optional deployment
	// fallback REDCHEF_MCP_TOKEN. Not wrapped in session/cookie auth and
	// exempt from CSRF checks because it never authenticates via cookies.
	//
	// Register one pattern per method: an unmethoded "/api/mcp" pattern
	// conflicts with "GET /api/" in Go 1.22+ ServeMux and panics at startup.
	// MCPAuth still answers every non-POST method with a JSON 405.
	mcpHandler := handlers.MCPAuth(http.HandlerFunc(handlers.MCP))
	mux.Handle("POST /api/mcp", mcpHandler)
	mux.Handle("GET /api/mcp", mcpHandler)
	mux.Handle("PUT /api/mcp", mcpHandler)
	mux.Handle("PATCH /api/mcp", mcpHandler)
	mux.Handle("DELETE /api/mcp", mcpHandler)

	// Public API (auth-aware via middleware)
	publicMux := http.NewServeMux()
	publicMux.HandleFunc("GET /api/posts", handlers.ListPosts)
	publicMux.HandleFunc("GET /api/posts/{id}", handlers.GetPost)
	publicMux.HandleFunc("GET /api/posts/{id}/comments", handlers.ListComments)
	publicMux.HandleFunc("GET /api/tags", handlers.ListTags)
	publicMux.HandleFunc("GET /api/trmnl/latest", handlers.TRMNLLatestPost)
	publicMux.HandleFunc("GET /api/favourites", handlers.ListFavourites)
	publicMux.HandleFunc("GET /api/settings/analytics", handlers.PublicGetAnalyticsSettings)
	mux.Handle("GET /api/", handlers.AuthMiddleware(publicMux))

	// Authenticated actions (session only — API tokens are for programmatic public API use)
	authMux := http.NewServeMux()
	authMux.HandleFunc("POST /api/posts/{id}/comments", handlers.CreateComment)
	authMux.HandleFunc("POST /api/posts/{id}/favourite", handlers.ToggleFavourite)
	authMux.HandleFunc("POST /api/posts/{id}/tip", handlers.CreateTip)
	mux.Handle("POST /api/posts/", handlers.AuthMiddleware(handlers.RequireAuth(authMux)))

	// Public create-post flow — reuses the admin upload handler for any authenticated user.
	mux.Handle("POST /api/posts", handlers.AuthMiddleware(handlers.RequireAuth(http.HandlerFunc(handlers.AdminUpload))))

	mux.Handle("DELETE /api/favourites/{id}", handlers.AuthMiddleware(handlers.RequireAuth(http.HandlerFunc(handlers.RemoveFavourite))))

	// API token management (session only — creating a token must not require one)
	tokenGuard := func(h http.HandlerFunc) http.Handler {
		return handlers.AuthMiddleware(handlers.RequireAuth(h))
	}
	mux.Handle("GET /api/tokens", tokenGuard(handlers.ListTokens))
	mux.Handle("POST /api/tokens", tokenGuard(handlers.CreateToken))
	mux.Handle("DELETE /api/tokens/{id}", tokenGuard(handlers.RevokeToken))
	mux.Handle("POST /api/tokens/{id}/rotate", tokenGuard(handlers.RotateToken))

	// Admin API (authenticated as admin)
	adminMux := http.NewServeMux()
	adminMux.HandleFunc("GET /api/admin/audit", handlers.AdminListAuditLog)
	adminMux.HandleFunc("GET /api/admin/posts", handlers.AdminListPosts)
	adminMux.HandleFunc("POST /api/admin/upload", handlers.AdminUpload)
	adminMux.HandleFunc("DELETE /api/admin/posts/{id}", handlers.AdminDeletePost)
	adminMux.HandleFunc("PATCH /api/admin/posts/{id}", handlers.AdminUpdatePost)
	adminMux.HandleFunc("PUT /api/admin/posts/{id}/media", handlers.AdminReplaceMedia)
	adminMux.HandleFunc("GET /api/admin/users", handlers.AdminListUsers)
	adminMux.HandleFunc("PATCH /api/admin/users/{id}", handlers.AdminUpdateUser)
	adminMux.HandleFunc("DELETE /api/admin/users/{id}", handlers.AdminDeleteUser)
	adminMux.HandleFunc("GET /api/admin/posts/simple", handlers.AdminListAllPostsSimple)
	adminMux.HandleFunc("GET /api/admin/export", handlers.AdminExport)
	adminMux.HandleFunc("GET /api/admin/settings/profile", handlers.AdminGetProfile)
	adminMux.HandleFunc("PUT /api/admin/settings/profile", handlers.AdminUpdateProfile)
	adminMux.HandleFunc("GET /api/admin/settings/analytics", handlers.AdminGetAnalyticsSettings)
	adminMux.HandleFunc("PUT /api/admin/settings/analytics", handlers.AdminUpdateAnalyticsSettings)
	adminMux.HandleFunc("GET /api/admin/settings/email", handlers.AdminGetEmailSettings)
	adminMux.HandleFunc("PUT /api/admin/settings/email", handlers.AdminUpdateEmailSettings)
	adminMux.HandleFunc("GET /api/admin/settings/notifications", handlers.AdminGetNotificationSettings)
	adminMux.HandleFunc("PUT /api/admin/settings/notifications", handlers.AdminUpdateNotificationSettings)
	adminMux.HandleFunc("POST /api/admin/settings/notifications/test", handlers.AdminTestNotification)
	adminMux.HandleFunc("POST /api/admin/settings/notifications/vapid", handlers.AdminGenerateVAPIDKeys)
	adminMux.HandleFunc("GET /api/admin/comments", handlers.AdminListComments)
	adminMux.HandleFunc("DELETE /api/admin/comments/{id}", handlers.AdminDeleteComment)
	adminMux.HandleFunc("PUT /api/admin/posts/{id}/links", handlers.AdminSetPostLinks)
	adminMux.HandleFunc("GET /api/admin/posts/{id}/links", handlers.AdminGetPostLinks)
	mux.Handle("GET /api/admin/", handlers.AdminAuth(adminMux))
	mux.Handle("POST /api/admin/", handlers.AdminAuth(adminMux))
	mux.Handle("DELETE /api/admin/", handlers.AdminAuth(adminMux))
	mux.Handle("PATCH /api/admin/", handlers.AdminAuth(adminMux))
	mux.Handle("PUT /api/admin/", handlers.AdminAuth(adminMux))

	// Admin test email (POST with auth)
	mux.Handle("POST /api/admin/email/test", handlers.AdminAuth(http.HandlerFunc(handlers.AdminTestEmail)))

	// Old admin login/logout (redirect to new auth)
	mux.HandleFunc("POST /api/admin/login", handlers.Login)
	mux.HandleFunc("POST /api/admin/logout", handlers.Logout)

	// SPA fallback
	staticSub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		log.Fatalf("Failed to create static sub filesystem: %v", err)
	}
	staticHandler = http.FileServer(http.FS(staticSub))

	mux.HandleFunc("GET /setup", func(w http.ResponseWriter, r *http.Request) {
		hasUsers, err := db.HasUsers()
		if err == nil && hasUsers {
			http.Redirect(w, r, "/admin.html", http.StatusFound)
			return
		}
		r.URL.Path = "/setup.html"
		staticHandler.ServeHTTP(w, r)
	})

	// Shareable post page — serves the SPA shell with server-side injected
	// JSON-LD + Open Graph metadata so crawlers see post data without JS.
	// Note: path is rewritten to "/" (not "/index.html") because FileServer
	// 301-redirects /index.html to / and the post id would be lost.
	mux.HandleFunc("GET /posts/{id}", func(w http.ResponseWriter, r *http.Request) {
		handlers.RenderPostPage(w, r, indexHTMLCache())
	})

	// Password reset page — serves the SPA, which renders the reset modal
	// from the ?token= query parameter.
	mux.HandleFunc("GET /reset", func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = "/"
		staticHandler.ServeHTTP(w, r)
	})

	mux.Handle("GET /", staticHandler)

	// OpenTelemetry: opt-in via OTEL_* env vars, no-op otherwise. The handler
	// is always wrapped so spans/metrics appear as soon as an endpoint is set.
	shutdownOTel, err := setupOTel(context.Background())
	if err != nil {
		log.Printf("OpenTelemetry setup failed, continuing without it: %v", err)
	}
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdownOTel(flushCtx); err != nil {
			log.Printf("OpenTelemetry shutdown: %v", err)
		}
	}()

	handler := otelhttp.NewHandler(withMiddleware(handlers.AuditFallback(mux)), "redchef",
		otelhttp.WithServerName(otelServiceName()))

	// Drain in-flight requests and flush telemetry on SIGINT/SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := &http.Server{Addr: ":" + port, Handler: handler}
	go func() {
		log.Printf("RedChef starting on :%s", port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("Server failed: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("RedChef shutting down")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		log.Printf("HTTP server shutdown: %v", err)
	}
}

// corsAllowedOrigins returns the explicitly configured cross-origin allowlist
// (CORS_ALLOWED_ORIGINS, comma-separated). Same-origin requests are always
// allowed and need no configuration. Mobile/API clients that send no Origin
// header are unaffected.
func corsAllowedOrigins() []string {
	raw := strings.TrimSpace(os.Getenv("CORS_ALLOWED_ORIGINS"))
	if raw == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if origin := strings.TrimRight(strings.TrimSpace(part), "/"); origin != "" {
			out = append(out, origin)
		}
	}
	return out
}

func requestHost(r *http.Request) string {
	// Use the Host the client connected with. Do not trust X-Forwarded-Host:
	// it is client-controlled unless a trusted proxy strips it, and trusting it
	// would let an attacker make a cross-origin request look same-origin.
	return r.Host
}

func sameOrigin(r *http.Request, origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, requestHost(r))
}

func originAllowed(r *http.Request, origin string) bool {
	if sameOrigin(r, origin) {
		return true
	}
	for _, allowed := range corsAllowedOrigins() {
		if strings.EqualFold(strings.TrimRight(origin, "/"), allowed) {
			return true
		}
	}
	return false
}

func hasAuthCookie(r *http.Request) bool {
	if _, err := r.Cookie("session_token"); err == nil {
		return true
	}
	_, err := r.Cookie("admin_token")
	return err == nil
}

// withMiddleware applies an explicit CORS allowlist and blocks cross-origin
// cookie-authenticated mutations (CSRF). Non-browser clients without an Origin
// header keep working; browsers must send a same-origin Origin/Referer.
func withMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		allowed := origin != "" && originAllowed(r, origin)

		if origin != "" {
			w.Header().Add("Vary", "Origin")
		}
		if allowed {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		}

		if r.Method == http.MethodOptions {
			if origin != "" && !allowed {
				http.Error(w, "origin not allowed", http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}

		// The MCP route is bearer-only and never uses cookie auth, so cookie
		// CSRF checks do not apply to it. Device pairing start/poll are public
		// JSON endpoints called by the unauthenticated device; they carry no
		// ambient authority even if a browser also sends a cookie.
		path := r.URL.Path
		if path != "/api/mcp" && path != "/auth/device/start" && path != "/auth/device/poll" &&
			r.Method != http.MethodGet && r.Method != http.MethodHead && hasAuthCookie(r) {
			if origin != "" && !sameOrigin(r, origin) {
				http.Error(w, "cross-origin request rejected", http.StatusForbidden)
				return
			}
			if origin == "" {
				if referer := r.Header.Get("Referer"); referer != "" && !sameOrigin(r, referer) {
					http.Error(w, "cross-origin request rejected", http.StatusForbidden)
					return
				}
			}
		}

		log.Printf("%s %s", r.Method, r.URL.Path)
		next.ServeHTTP(w, r)
	})
}

func getEnv(key, fallback string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return fallback
}

var (
	indexOnce     sync.Once
	indexHTMLOnce []byte
)

// indexHTMLCache loads the embedded SPA shell once for metadata injection.
func indexHTMLCache() []byte {
	indexOnce.Do(func() {
		data, err := staticFiles.ReadFile("static/index.html")
		if err != nil {
			log.Printf("Failed to read embedded index.html: %v", err)
			return
		}
		indexHTMLOnce = data
	})
	return indexHTMLOnce
}
