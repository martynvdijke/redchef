package handlers

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"redchef/db"
)

// Token secrets are shown exactly once at creation; only the SHA-256 hash is stored.
const apiTokenPrefix = "rc_"

func generateApiTokenSecret() (secret string, hash string, err error) {
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return "", "", err
	}
	secret = apiTokenPrefix + base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(secret))
	hash = hex.EncodeToString(sum[:])
	return secret, hash, nil
}

func hashApiToken(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// CreateToken issues a new API token for the session user; the secret is
// returned once in this response and never again.
func CreateToken(w http.ResponseWriter, r *http.Request) {
	userID := getUserID(r)
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		name = "unnamed"
	}
	if len(name) > 100 {
		jsonError(w, "name too long (max 100 chars)", http.StatusBadRequest)
		return
	}
	secret, hash, err := generateApiTokenSecret()
	if err != nil {
		jsonError(w, "failed to generate token", http.StatusInternalServerError)
		return
	}
	id, err := db.CreateApiToken(userID, name, hash)
	if err != nil {
		jsonError(w, "failed to create token", http.StatusInternalServerError)
		return
	}
	auditRequest(r, AuditEvent{
		Action:     "auth.token.create",
		EntityType: "token",
		EntityID:   strconv.FormatInt(id, 10),
		Summary:    auditActorName(r) + " created API token #" + strconv.FormatInt(id, 10) + " (" + name + ")",
		HTTPStatus: http.StatusCreated,
		Metadata:   map[string]any{"token_id": id, "name": name},
	})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"id":         id,
		"name":       name,
		"token":      secret,
		"created_at": time.Now().UTC(),
	})
}

// ListTokens returns metadata for the session user's tokens (no secrets).
func ListTokens(w http.ResponseWriter, r *http.Request) {
	tokens, err := db.ListApiTokens(getUserID(r))
	if err != nil {
		jsonError(w, "failed to list tokens", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(tokens)
}

// RevokeToken revokes one of the session user's tokens by id.
func RevokeToken(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		jsonError(w, "invalid token id", http.StatusBadRequest)
		return
	}
	userID := getUserID(r)
	name := ""
	if tokens, lerr := db.ListApiTokens(userID); lerr == nil {
		for _, t := range tokens {
			if t.ID == id {
				name = t.Name
				break
			}
		}
	}
	if !db.RevokeApiToken(id, userID) {
		jsonError(w, "token not found", http.StatusNotFound)
		return
	}
	auditRequest(r, AuditEvent{
		Action:     "auth.token.revoke",
		EntityType: "token",
		EntityID:   strconv.FormatInt(id, 10),
		Summary:    auditActorName(r) + " revoked API token #" + strconv.FormatInt(id, 10),
		HTTPStatus: http.StatusOK,
		Metadata:   map[string]any{"token_id": id, "name": name},
	})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]bool{"revoked": true})
}

// RotateToken revokes an existing token and issues a replacement; the new
// secret is returned once.
func RotateToken(w http.ResponseWriter, r *http.Request) {
	userID := getUserID(r)
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		jsonError(w, "invalid token id", http.StatusBadRequest)
		return
	}
	tokens, err := db.ListApiTokens(userID)
	if err != nil {
		jsonError(w, "failed to rotate token", http.StatusInternalServerError)
		return
	}
	var target *db.ApiToken
	for i := range tokens {
		if tokens[i].ID == id && tokens[i].RevokedAt == nil {
			target = &tokens[i]
			break
		}
	}
	if target == nil {
		jsonError(w, "token not found", http.StatusNotFound)
		return
	}
	db.RevokeApiToken(id, userID)
	secret, hash, err := generateApiTokenSecret()
	if err != nil {
		jsonError(w, "failed to rotate token", http.StatusInternalServerError)
		return
	}
	newID, err := db.CreateApiToken(userID, target.Name, hash)
	if err != nil {
		jsonError(w, "failed to rotate token", http.StatusInternalServerError)
		return
	}
	auditRequest(r, AuditEvent{
		Action:     "auth.token.rotate",
		EntityType: "token",
		EntityID:   strconv.FormatInt(newID, 10),
		Summary:    auditActorName(r) + " rotated API token #" + strconv.FormatInt(id, 10) + " into #" + strconv.FormatInt(newID, 10) + " (" + target.Name + ")",
		HTTPStatus: http.StatusOK,
		Metadata:   map[string]any{"revoked_token_id": id, "new_token_id": newID, "name": target.Name},
	})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"id":         newID,
		"name":       target.Name,
		"token":      secret,
		"created_at": time.Now().UTC(),
	})
}
