package db

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// MobileAuthCodeTTL is how long an OIDC handoff code can be exchanged.
const MobileAuthCodeTTL = 2 * time.Minute

// ErrMobileAuthCodeInvalid is returned when a handoff code is unknown,
// already used, or expired.
var ErrMobileAuthCodeInvalid = errors.New("invalid or expired mobile auth code")

// MobileAuthCodeHash hashes a raw handoff code for storage/lookup. Only the
// SHA-256 hex digest is persisted, never the raw code.
func MobileAuthCodeHash(code string) string {
	return sha256Hash(code)
}

// CreateMobileAuthCode stores a hashed one-time login handoff code.
func CreateMobileAuthCode(userID int64, codeHash string, expiresAt time.Time) error {
	now := time.Now().UTC()
	// Opportunistic cleanup; failures here must not block issuing a code.
	DB.Exec("DELETE FROM mobile_auth_codes WHERE expires_at <= ? OR used_at IS NOT NULL", formatSQLTime(now))
	_, err := DB.Exec(
		"INSERT INTO mobile_auth_codes (code_hash, user_id, created_at, expires_at) VALUES (?, ?, ?, ?)",
		codeHash, userID, formatSQLTime(now), formatSQLTime(expiresAt),
	)
	return err
}

// ConsumeMobileAuthCode atomically marks a valid code as used and returns the
// user it belongs to. A code can be consumed at most once, even when redeemed
// concurrently.
func ConsumeMobileAuthCode(codeHash string) (int64, error) {
	tx, err := DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	now := time.Now().UTC()
	var userID int64
	var expiresRaw, usedRaw sql.NullString
	err = tx.QueryRow(
		"SELECT user_id, expires_at, used_at FROM mobile_auth_codes WHERE code_hash = ?",
		codeHash,
	).Scan(&userID, &expiresRaw, &usedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrMobileAuthCodeInvalid
	}
	if err != nil {
		return 0, err
	}
	if usedRaw.Valid && strings.TrimSpace(usedRaw.String) != "" {
		return 0, ErrMobileAuthCodeInvalid
	}
	if !expiresRaw.Valid || strings.TrimSpace(expiresRaw.String) == "" {
		return 0, ErrMobileAuthCodeInvalid
	}
	expiresAt, err := parseTime(expiresRaw.String)
	if err != nil || !now.Before(expiresAt) {
		return 0, ErrMobileAuthCodeInvalid
	}

	res, err := tx.Exec(
		"UPDATE mobile_auth_codes SET used_at = ? WHERE code_hash = ? AND used_at IS NULL",
		formatSQLTime(now), codeHash,
	)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return 0, ErrMobileAuthCodeInvalid
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return userID, nil
}
