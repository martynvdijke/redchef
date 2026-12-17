package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"redchef/db"
)

// MobileExchange trades a one-time OIDC handoff code for a normal session
// cookie. It is intentionally unauthenticated: the code is proof of login.
func MobileExchange(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Code) == "" {
		jsonError(w, "invalid request", http.StatusBadRequest)
		return
	}
	userID, err := db.ConsumeMobileAuthCode(db.MobileAuthCodeHash(strings.TrimSpace(req.Code)))
	if err != nil {
		if errors.Is(err, db.ErrMobileAuthCodeInvalid) {
			jsonError(w, "invalid or expired code", http.StatusBadRequest)
			return
		}
		jsonError(w, "internal error", http.StatusInternalServerError)
		return
	}
	user, err := db.GetUserByID(userID)
	if err != nil {
		jsonError(w, "invalid or expired code", http.StatusBadRequest)
		return
	}
	session, err := db.CreateUserSession(user.ID)
	if err != nil {
		jsonError(w, "failed to create session", http.StatusInternalServerError)
		return
	}
	var sub string
	_ = db.DB.QueryRow("SELECT COALESCE(oidc_sub, '') FROM users WHERE id = ?", user.ID).Scan(&sub)
	if _, err := db.DB.Exec("UPDATE user_sessions SET auth_method = 'oidc', oidc_sub = ? WHERE token = ?", sub, session.Token); err != nil {
		db.DeleteUserSession(session.Token)
		jsonError(w, "failed to create session", http.StatusInternalServerError)
		return
	}
	setSessionCookie(w, r, session.Token)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"session": session.Token})
}
