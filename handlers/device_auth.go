package handlers

import (
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"redchef/db"
)

//go:embed templates/device.html
var deviceTemplateFS embed.FS

// ── Rate limiting ──

type slidingLimiter struct {
	mu     sync.Mutex
	events map[string][]time.Time
}

func (l *slidingLimiter) blocked(key string, limit int, window time.Duration, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-window)
	evs := l.events[key]
	kept := evs[:0]
	for _, t := range evs {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	l.events[key] = kept
	return len(kept) >= limit
}

func (l *slidingLimiter) add(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.events == nil {
		l.events = make(map[string][]time.Time)
	}
	l.events[key] = append(l.events[key], now)
	if len(l.events) > 4096 {
		cutoff := now.Add(-24 * time.Hour)
		for k, evs := range l.events {
			if len(evs) == 0 || evs[len(evs)-1].Before(cutoff) {
				delete(l.events, k)
			}
		}
	}
}

func (l *slidingLimiter) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = make(map[string][]time.Time)
}

var (
	deviceStartMinuteLimiter = &slidingLimiter{}
	deviceStartHourLimiter   = &slidingLimiter{}
	devicePollMinuteLimiter  = &slidingLimiter{}
	deviceApproveFailLimiter = &slidingLimiter{}

	devicePollMu        sync.Mutex
	deviceLastPoll      = make(map[string]time.Time)
	deviceMinPollPeriod = 2 * time.Second
)

func resetDevicePairingLimits() {
	deviceStartMinuteLimiter.reset()
	deviceStartHourLimiter.reset()
	devicePollMinuteLimiter.reset()
	deviceApproveFailLimiter.reset()
	devicePollMu.Lock()
	deviceLastPoll = make(map[string]time.Time)
	devicePollMu.Unlock()
}

func devicePollTooFast(deviceCodeHash string, now time.Time) bool {
	devicePollMu.Lock()
	defer devicePollMu.Unlock()
	last, ok := deviceLastPoll[deviceCodeHash]
	if ok && now.Sub(last) < deviceMinPollPeriod {
		return true
	}
	deviceLastPoll[deviceCodeHash] = now
	if len(deviceLastPoll) > 1024 {
		cutoff := now.Add(-time.Hour)
		for k, t := range deviceLastPoll {
			if t.Before(cutoff) {
				delete(deviceLastPoll, k)
			}
		}
	}
	return false
}

// ── Helpers ──

func deviceHostOnly(remoteAddr string) string {
	addr := strings.TrimSpace(remoteAddr)
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

func isPrivateOrLoopbackHost(host string) bool {
	ip := net.ParseIP(host)
	if ip == nil {
		return host == "localhost"
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

// deviceClientIP returns the caller address. Proxy headers are only consulted
// when the direct peer is a local/private address (the reverse proxy).
func deviceClientIP(r *http.Request) string {
	remote := deviceHostOnly(r.RemoteAddr)
	if isPrivateOrLoopbackHost(remote) {
		if realIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); realIP != "" {
			if host := deviceHostOnly(realIP); host != "" {
				return host
			}
		}
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			first := strings.TrimSpace(strings.Split(xff, ",")[0])
			if first != "" {
				return deviceHostOnly(first)
			}
		}
	}
	return remote
}

func devicePublicBaseURL(r *http.Request) string {
	for _, key := range []string{"BASE_URL", "PUBLIC_URL"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return strings.TrimRight(v, "/")
		}
	}
	scheme := "http"
	if isSecureRequest(r) {
		scheme = "https"
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		host = "localhost"
	}
	return scheme + "://" + host
}

func deviceCSRFToken(sessionToken string) string {
	sum := sha256.Sum256([]byte("redchef:device-csrf:" + sessionToken))
	return hex.EncodeToString(sum[:])
}

func validDeviceCSRF(r *http.Request, formToken string) bool {
	sessionToken := getSessionToken(r)
	if sessionToken == "" {
		return false
	}
	expected := deviceCSRFToken(sessionToken)
	return subtle.ConstantTimeCompare([]byte(expected), []byte(strings.TrimSpace(formToken))) == 1
}

func formatDisplayCode(normalized string) string {
	if len(normalized) == db.DeviceUserCodeLen {
		return normalized[:3] + "-" + normalized[3:]
	}
	return normalized
}

func deviceUserDisplayName(user *db.User) string {
	if user == nil {
		return ""
	}
	if strings.TrimSpace(user.Username) != "" {
		return user.Username
	}
	return user.Email
}

func writeDeviceJSON(w http.ResponseWriter, status int, payload map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(payload)
}

func writeDeviceError(w http.ResponseWriter, status int, code, description string, retryAfter string) {
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	payload := map[string]any{"error": code}
	if description != "" {
		payload["error_description"] = description
	}
	writeDeviceJSON(w, status, payload)
}

// ── JSON endpoints ──

// DeviceStart begins a device pairing request. It is public because the device
// has no session yet, and is exempt from cookie CSRF checks.
func DeviceStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ip := deviceClientIP(r)
	now := time.Now()
	if deviceStartHourLimiter.blocked(ip, 10, time.Hour, now) ||
		deviceStartMinuteLimiter.blocked(ip, 5, time.Minute, now) {
		writeDeviceError(w, http.StatusTooManyRequests, "rate_limited", "Too many pairing attempts. Try again later.", "60")
		return
	}
	deviceStartHourLimiter.add(ip, now)
	deviceStartMinuteLimiter.add(ip, now)

	var body struct {
		DeviceName string `json:"device_name"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeDeviceError(w, http.StatusBadRequest, "invalid_request", "The request body must be a JSON object.", "")
		return
	}

	deviceName := strings.TrimSpace(body.DeviceName)
	if len([]rune(deviceName)) > 200 {
		deviceName = string([]rune(deviceName)[:200])
	}
	if deviceName == "" {
		deviceName = strings.TrimSpace(r.UserAgent())
	}
	if deviceName == "" {
		deviceName = strings.TrimSpace(r.Host)
	}
	if len([]rune(deviceName)) > 200 {
		deviceName = string([]rune(deviceName)[:200])
	}

	start, err := db.StartDeviceAuthorization(ip, deviceName)
	if err != nil {
		writeDeviceError(w, http.StatusInternalServerError, "server_error", "Could not start pairing.", "")
		return
	}
	verificationURI := devicePublicBaseURL(r) + "/auth/device"
	start.VerificationURI = verificationURI
	start.VerificationURIComplete = verificationURI + "?code=" + url.QueryEscape(start.UserCode)

	auditRequest(r, AuditEvent{
		Action:        "auth.device.start",
		EntityType:    "device",
		Summary:       "device pairing started for " + deviceName,
		ActorType:     "device",
		ActorUsername: deviceName,
		AuthMethod:    "device",
		HTTPStatus:    http.StatusOK,
		Metadata:      map[string]any{"device_name": deviceName},
	})

	w.Header().Set("Cache-Control", "no-store")
	writeDeviceJSON(w, http.StatusOK, map[string]any{
		"device_code":               start.DeviceCode,
		"user_code":                 start.UserCode,
		"verification_uri":          start.VerificationURI,
		"verification_uri_complete": start.VerificationURIComplete,
		"expires_in":                start.ExpiresIn,
		"interval":                  start.Interval,
	})
}

// DevicePoll reports whether the browser approved the request and, once, hands
// back a normal session for the device. Public and exempt from cookie CSRF.
func DevicePoll(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ip := deviceClientIP(r)
	now := time.Now()
	if devicePollMinuteLimiter.blocked(ip, 60, time.Minute, now) {
		writeDeviceError(w, http.StatusTooManyRequests, "rate_limited", "Too many poll requests.", "60")
		return
	}
	devicePollMinuteLimiter.add(ip, now)

	var body struct {
		DeviceCode string `json:"device_code"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeDeviceError(w, http.StatusBadRequest, "invalid_request", "The request body must be a JSON object.", "")
		return
	}
	deviceCode := strings.TrimSpace(body.DeviceCode)
	if deviceCode == "" {
		writeDeviceError(w, http.StatusBadRequest, "invalid_request", "device_code is required.", "")
		return
	}

	token, err := db.PollDeviceAuthorization(deviceCode)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrDevicePending):
			if devicePollTooFast(db.DeviceCodeHash(deviceCode), time.Now()) {
				writeDeviceError(w, http.StatusBadRequest, "slow_down", "Polling too quickly.", "5")
				return
			}
			writeDeviceError(w, http.StatusBadRequest, "authorization_pending", "Waiting for approval in the browser.", "2")
		case errors.Is(err, db.ErrDeviceDenied):
			writeDeviceError(w, http.StatusBadRequest, "access_denied", "The sign-in request was denied.", "")
		case errors.Is(err, db.ErrDeviceExpired):
			writeDeviceError(w, http.StatusBadRequest, "expired_token", "This sign-in request has expired. Start again.", "")
		case errors.Is(err, db.ErrDeviceInvalid):
			writeDeviceError(w, http.StatusBadRequest, "invalid_grant", "This sign-in request is invalid or was already used.", "")
		default:
			writeDeviceError(w, http.StatusInternalServerError, "server_error", "Could not check pairing status.", "")
		}
		return
	}

	setSessionCookie(w, r, token.Token)
	user := token.User
	writeDeviceJSON(w, http.StatusOK, map[string]any{
		"session":     token.Token,
		"token":       token.Token,
		"token_type":  "Cookie",
		"cookie_name": "session_token",
		"expires_in":  int(db.SessionTTL().Seconds()),
		"user": map[string]any{
			"id":       user.ID,
			"name":     deviceUserDisplayName(user),
			"username": user.Username,
			"email":    user.Email,
			"role":     user.Role,
		},
	})
}

// ── Approval page ──

type devicePageData struct {
	Title       string
	Description string
	State       string // entry, pending, approved, denied, expired, invalid
	CodeInput   string
	CodeDisplay string
	Device      string
	IP          string
	RequestedAt string
	Email       string
	Message     string
	CSRF        string
}

func writeDevicePage(w http.ResponseWriter, r *http.Request, status int, data devicePageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if data.CSRF == "" {
		data.CSRF = deviceCSRFToken(getSessionToken(r))
	}
	if data.Title == "" {
		data.Title = "Pair a device"
	}
	if data.Description == "" {
		data.Description = "Approve a RedChef sign-in requested by another device."
	}
	tmpl, err := legalLayout.Clone()
	if err != nil {
		http.Error(w, "could not render device page", http.StatusInternalServerError)
		return
	}
	raw, err := deviceTemplateFS.ReadFile("templates/device.html")
	if err == nil {
		_, err = tmpl.Parse(string(raw))
	}
	if err != nil {
		http.Error(w, "could not render device page", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(status)
	if err := tmpl.ExecuteTemplate(w, "layout", data); err != nil {
		// Response is partially written; nothing better can be done here.
		return
	}
}

// DeviceApprovalPage shows the browser half of the pairing flow. The visitor
// must already be signed in; otherwise they are sent to login with a return
// URL that brings them back here.
func DeviceApprovalPage(w http.ResponseWriter, r *http.Request) {
	userID := getUserID(r)
	if userID == 0 {
		http.Redirect(w, r, "/?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
		return
	}
	data := devicePageData{
		Email: "",
		CSRF:  deviceCSRFToken(getSessionToken(r)),
	}
	if user, err := db.GetUserByID(userID); err == nil {
		data.Email = user.Email
	}

	rawCode := strings.TrimSpace(r.URL.Query().Get("code"))
	statusParam := strings.TrimSpace(r.URL.Query().Get("status"))
	// A redirect after an action carries the code; display it grouped.
	if rawCode == "" {
		if statusParam == "denied" {
			data.State = "denied"
			data.Message = "The sign-in request was denied."
			writeDevicePage(w, r, http.StatusOK, data)
			return
		}
		if statusParam == "approved" {
			data.State = "approved"
			data.Message = "The device is signed in."
			writeDevicePage(w, r, http.StatusOK, data)
			return
		}
		data.State = "entry"
		data.Message = "Enter the 6-character code shown on your device."
		writeDevicePage(w, r, http.StatusOK, data)
		return
	}

	normalized, ok := db.NormalizeDeviceUserCode(rawCode)
	if !ok {
		data.State = "invalid"
		data.CodeInput = rawCode
		data.Message = "That code is not valid. Codes are 6 characters from A-Z and 2-9 (no 0, 1, I or O)."
		writeDevicePage(w, r, http.StatusBadRequest, data)
		return
	}
	data.CodeInput = formatDisplayCode(normalized)
	data.CodeDisplay = formatDisplayCode(normalized)

	req, err := db.GetDeviceAuthorization(normalized)
	if errors.Is(err, db.ErrDeviceNotFound) {
		data.State = "invalid"
		data.Message = "That code is not valid or has expired. Start again from your device."
		writeDevicePage(w, r, http.StatusBadRequest, data)
		return
	}
	if err != nil {
		http.Error(w, "could not check pairing request", http.StatusInternalServerError)
		return
	}
	data.Device = req.DeviceName
	data.IP = req.IP
	if !req.CreatedAt.IsZero() {
		data.RequestedAt = req.CreatedAt.UTC().Format("2006-01-02 15:04 UTC")
	}
	switch req.State {
	case "approved":
		data.State = "approved"
		data.Message = "You're signed in. Return to your device; you can close this tab."
		writeDevicePage(w, r, http.StatusOK, data)
	case "denied":
		data.State = "denied"
		data.Message = "The sign-in request was denied. The device was not signed in."
		writeDevicePage(w, r, http.StatusOK, data)
	case "expired":
		data.State = "expired"
		data.Message = "This code has expired. Start again from your device."
		writeDevicePage(w, r, http.StatusBadRequest, data)
	default:
		data.State = "pending"
		data.Message = "Check that this code matches the one shown on your device. Only approve if you started this sign-in."
		writeDevicePage(w, r, http.StatusOK, data)
	}
}

// DeviceApprove binds a pending request to the signed-in browser user.
func DeviceApprove(w http.ResponseWriter, r *http.Request) {
	userID := getUserID(r)
	if userID == 0 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	ip := deviceClientIP(r)
	failKey := strconv.FormatInt(userID, 10) + "|" + ip
	now := time.Now()
	if deviceApproveFailLimiter.blocked(failKey, 10, 15*time.Minute, now) {
		w.Header().Set("Retry-After", "900")
		http.Error(w, "too many failed attempts", http.StatusTooManyRequests)
		return
	}

	data := devicePageData{
		Email: "",
		CSRF:  deviceCSRFToken(getSessionToken(r)),
		Title: "Approve device sign-in",
	}
	if user, err := db.GetUserByID(userID); err == nil {
		data.Email = user.Email
	}

	if !validDeviceCSRF(r, r.FormValue("csrf_token")) {
		deviceApproveFailLimiter.add(failKey, now)
		auditFailure(r, "auth.device.approve.failure", "device", "", "device pairing approval denied (bad csrf token)", http.StatusForbidden, map[string]any{"reason": "invalid_csrf"})
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}

	rawCode := strings.TrimSpace(r.FormValue("code"))
	normalized, ok := db.NormalizeDeviceUserCode(rawCode)
	if !ok {
		deviceApproveFailLimiter.add(failKey, now)
		auditFailure(r, "auth.device.approve.failure", "device", "", "device pairing approval failed (invalid code)", http.StatusBadRequest, map[string]any{"reason": "invalid_code"})
		data.State = "invalid"
		data.CodeInput = rawCode
		data.Message = "That code is not valid. Codes are 6 characters from A-Z and 2-9 (no 0, 1, I or O)."
		writeDevicePage(w, r, http.StatusBadRequest, data)
		return
	}
	data.CodeInput = formatDisplayCode(normalized)
	data.CodeDisplay = formatDisplayCode(normalized)

	err := db.ApproveDeviceAuthorization(userID, normalized)
	if err != nil {
		deviceApproveFailLimiter.add(failKey, now)
		switch {
		case errors.Is(err, db.ErrDeviceExpired):
			data.State = "expired"
			data.Message = "This code has expired. Start again from your device."
		case errors.Is(err, db.ErrDeviceDenied):
			data.State = "denied"
			data.Message = "This sign-in request was already denied."
		case errors.Is(err, db.ErrDeviceNotFound), errors.Is(err, db.ErrDeviceInvalid):
			data.State = "invalid"
			data.Message = "This sign-in request is no longer valid. It may have expired, been denied, or already been approved by another account."
		default:
			http.Error(w, "could not approve sign-in request", http.StatusInternalServerError)
			return
		}
		writeDevicePage(w, r, http.StatusBadRequest, data)
		return
	}

	auditRequest(r, AuditEvent{
		Action:     "auth.device.approve",
		EntityType: "device",
		Summary:    "approved device sign-in request " + strings.ToUpper(normalized),
		AuthMethod: "session",
		HTTPStatus: http.StatusSeeOther,
		Metadata:   map[string]any{"device_code_status": "approved"},
	})
	http.Redirect(w, r, "/auth/device?code="+url.QueryEscape(normalized)+"&status=approved", http.StatusSeeOther)
}

// DeviceDeny cancels a pending request so the device's poll reports access_denied.
func DeviceDeny(w http.ResponseWriter, r *http.Request) {
	userID := getUserID(r)
	if userID == 0 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	data := devicePageData{
		Email: "",
		CSRF:  deviceCSRFToken(getSessionToken(r)),
		Title: "Deny device sign-in",
	}
	if user, err := db.GetUserByID(userID); err == nil {
		data.Email = user.Email
	}
	if !validDeviceCSRF(r, r.FormValue("csrf_token")) {
		auditFailure(r, "auth.device.deny.failure", "device", "", "device pairing denial denied (bad csrf token)", http.StatusForbidden, map[string]any{"reason": "invalid_csrf"})
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}
	rawCode := strings.TrimSpace(r.FormValue("code"))
	normalized, ok := db.NormalizeDeviceUserCode(rawCode)
	if !ok {
		auditFailure(r, "auth.device.deny.failure", "device", "", "device pairing denial failed (invalid code)", http.StatusBadRequest, map[string]any{"reason": "invalid_code"})
		data.State = "invalid"
		data.CodeInput = rawCode
		data.Message = "That code is not valid."
		writeDevicePage(w, r, http.StatusBadRequest, data)
		return
	}
	if err := db.DenyDeviceAuthorization(userID, normalized); err != nil {
		data.CodeInput = formatDisplayCode(normalized)
		data.CodeDisplay = formatDisplayCode(normalized)
		switch {
		case errors.Is(err, db.ErrDeviceExpired):
			data.State = "expired"
			data.Message = "This code has expired."
		case errors.Is(err, db.ErrDeviceNotFound), errors.Is(err, db.ErrDeviceInvalid):
			data.State = "invalid"
			data.Message = "This sign-in request is no longer valid."
		default:
			http.Error(w, "could not deny sign-in request", http.StatusInternalServerError)
			return
		}
		writeDevicePage(w, r, http.StatusBadRequest, data)
		return
	}
	auditRequest(r, AuditEvent{
		Action:     "auth.device.deny",
		EntityType: "device",
		Summary:    "denied device sign-in request " + strings.ToUpper(normalized),
		AuthMethod: "session",
		HTTPStatus: http.StatusSeeOther,
		Metadata:   map[string]any{"device_code_status": "denied"},
	})
	http.Redirect(w, r, "/auth/device?code="+url.QueryEscape(normalized)+"&status=denied", http.StatusSeeOther)
}
