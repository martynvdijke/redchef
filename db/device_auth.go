package db

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"math/big"
	"strings"
	"time"
	"unicode"
)

const (
	// DeviceCodeTTL is how long the device has to complete browser approval.
	DeviceCodeTTL = 10 * time.Minute
	// DevicePollInterval is the minimum number of seconds between polls.
	DevicePollInterval = 2
	// DeviceUserCodeLen is the number of characters in a user-facing code.
	DeviceUserCodeLen = 6
	// DeviceUserCodeAlphabet excludes ambiguous characters I, O, 0 and 1.
	DeviceUserCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
)

var (
	// ErrDevicePending means the browser has not approved the request yet.
	ErrDevicePending = errors.New("device authorization pending")
	// ErrDeviceDenied means the request was denied in the browser.
	ErrDeviceDenied = errors.New("device authorization denied")
	// ErrDeviceExpired means the request has passed its expiry time.
	ErrDeviceExpired = errors.New("device authorization expired")
	// ErrDeviceInvalid means the request is unknown, used or otherwise unusable.
	ErrDeviceInvalid = errors.New("device authorization invalid")
	// ErrDeviceNotFound means no request exists for the user code.
	ErrDeviceNotFound = errors.New("device authorization not found")
)

// DeviceStart is returned when a device starts a pairing request.
type DeviceStart struct {
	DeviceCode              string
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	ExpiresIn               int
	Interval                int
}

// DeviceRequest describes a pending or completed request for the approval page.
type DeviceRequest struct {
	UserCode   string
	DeviceName string
	IP         string
	State      string // pending, approved, denied, expired
	CreatedAt  time.Time
	ExpiresAt  time.Time
}

// DeviceToken is a normal session issued after browser approval.
type DeviceToken struct {
	Token      string
	ExpiresAt  time.Time
	User       *User
	DeviceName string
}

// NormalizeDeviceUserCode uppercases a user-entered code, strips spaces, dashes
// and underscores, and validates its length and alphabet. The returned value is
// the 6-character wire format without a separator.
func NormalizeDeviceUserCode(raw string) (string, bool) {
	var b strings.Builder
	for _, r := range strings.ToUpper(raw) {
		if unicode.IsSpace(r) || r == '-' || r == '_' {
			continue
		}
		b.WriteRune(r)
	}
	code := b.String()
	if len(code) != DeviceUserCodeLen {
		return code, false
	}
	for _, r := range code {
		if !strings.ContainsRune(DeviceUserCodeAlphabet, r) {
			return code, false
		}
	}
	return code, true
}

// DeviceCodeHash returns the SHA-256 hex digest stored for a raw device code.
func DeviceCodeHash(raw string) string {
	return sha256Hash(raw)
}

// DeviceUserCodeHash returns the SHA-256 hex digest stored for a normalized
// user code.
func DeviceUserCodeHash(normalized string) string {
	return sha256Hash(normalized)
}

func generateDeviceCode() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func generateDeviceUserCode() (string, error) {
	max := big.NewInt(int64(len(DeviceUserCodeAlphabet)))
	b := make([]byte, DeviceUserCodeLen)
	for i := range b {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b[i] = DeviceUserCodeAlphabet[n.Int64()]
	}
	return string(b), nil
}

func truncateDeviceText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// cleanupDeviceAuthorizations removes rows that can no longer be used.
func cleanupDeviceAuthorizations(now time.Time) {
	DB.Exec("DELETE FROM device_authorizations WHERE expires_at <= ?", formatSQLTime(now))
	DB.Exec(
		"DELETE FROM device_authorizations WHERE (consumed_at IS NOT NULL OR denied_at IS NOT NULL) AND created_at < ?",
		formatSQLTime(now.Add(-24*time.Hour)),
	)
}

// pruneDeviceAuthorizations keeps recently expired rows so a poll can still
// report expired_token, while discarding old terminal rows.
func pruneDeviceAuthorizations(now time.Time) {
	cutoff := formatSQLTime(now.Add(-24 * time.Hour))
	DB.Exec("DELETE FROM device_authorizations WHERE expires_at < ?", cutoff)
	DB.Exec(
		"DELETE FROM device_authorizations WHERE (consumed_at IS NOT NULL OR denied_at IS NOT NULL) AND created_at < ?",
		cutoff,
	)
}

// StartDeviceAuthorization creates a pending pairing request. Only hashes of
// the device code and user code are stored.
func StartDeviceAuthorization(ip, deviceName string) (*DeviceStart, error) {
	now := time.Now().UTC()
	cleanupDeviceAuthorizations(now)

	deviceCode, err := generateDeviceCode()
	if err != nil {
		return nil, err
	}
	deviceCodeHash := DeviceCodeHash(deviceCode)
	expiresAt := now.Add(DeviceCodeTTL)
	deviceName = truncateDeviceText(strings.TrimSpace(deviceName), 200)
	ip = truncateDeviceText(strings.TrimSpace(ip), 100)

	var userCode string
	for attempt := 0; attempt < 3; attempt++ {
		candidate, err := generateDeviceUserCode()
		if err != nil {
			return nil, err
		}
		_, err = DB.Exec(
			`INSERT INTO device_authorizations
				(device_code_hash, user_code_hash, device_name, ip, created_at, expires_at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			deviceCodeHash,
			DeviceUserCodeHash(candidate),
			deviceName,
			ip,
			formatSQLTime(now),
			formatSQLTime(expiresAt),
		)
		if err == nil {
			userCode = candidate
			break
		}
		if !strings.Contains(strings.ToLower(err.Error()), "unique") || attempt == 2 {
			return nil, err
		}
	}

	return &DeviceStart{
		DeviceCode: deviceCode,
		UserCode:   userCode,
		ExpiresIn:  int(DeviceCodeTTL.Seconds()),
		Interval:   DevicePollInterval,
	}, nil
}

// GetDeviceAuthorization looks up a request by user code for the approval page.
func GetDeviceAuthorization(userCode string) (*DeviceRequest, error) {
	code, ok := NormalizeDeviceUserCode(userCode)
	if !ok {
		return nil, ErrDeviceNotFound
	}
	var req DeviceRequest
	var createdAt, expiresAt string
	var userID sql.NullInt64
	var approvedAt, deniedAt sql.NullString
	err := DB.QueryRow(
		`SELECT device_name, ip, created_at, expires_at, user_id, approved_at, denied_at
		 FROM device_authorizations WHERE user_code_hash = ?`,
		DeviceUserCodeHash(code),
	).Scan(&req.DeviceName, &req.IP, &createdAt, &expiresAt, &userID, &approvedAt, &deniedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrDeviceNotFound
	}
	if err != nil {
		return nil, err
	}
	req.UserCode = code
	req.CreatedAt, _ = parseTime(createdAt)
	req.ExpiresAt, _ = parseTime(expiresAt)
	now := time.Now().UTC()
	switch {
	case !req.ExpiresAt.IsZero() && !now.Before(req.ExpiresAt):
		req.State = "expired"
	case deniedAt.Valid && strings.TrimSpace(deniedAt.String) != "":
		req.State = "denied"
	case approvedAt.Valid && strings.TrimSpace(approvedAt.String) != "" && userID.Valid:
		req.State = "approved"
	default:
		req.State = "pending"
	}
	return &req, nil
}

// ApproveDeviceAuthorization binds a pending request to the signed-in user.
// Repeating an approval by the same user is idempotent.
func ApproveDeviceAuthorization(userID int64, rawCode string) error {
	code, ok := NormalizeDeviceUserCode(rawCode)
	if !ok {
		return ErrDeviceInvalid
	}
	now := time.Now().UTC()
	nowSQL := formatSQLTime(now)
	hash := DeviceUserCodeHash(code)

	res, err := DB.Exec(
		`UPDATE device_authorizations SET user_id = ?, approved_at = ?
		 WHERE user_code_hash = ?
		   AND user_id IS NULL AND approved_at IS NULL
		   AND denied_at IS NULL AND consumed_at IS NULL
		   AND expires_at > ?`,
		userID, nowSQL, hash, nowSQL,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}

	var existingUser sql.NullInt64
	var expiresRaw string
	var approvedAt, deniedAt, consumedAt sql.NullString
	err = DB.QueryRow(
		`SELECT user_id, expires_at, approved_at, denied_at, consumed_at
		 FROM device_authorizations WHERE user_code_hash = ?`,
		hash,
	).Scan(&existingUser, &expiresRaw, &approvedAt, &deniedAt, &consumedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDeviceNotFound
	}
	if err != nil {
		return err
	}
	if deniedAt.Valid && strings.TrimSpace(deniedAt.String) != "" {
		return ErrDeviceDenied
	}
	expiresAt, _ := parseTime(expiresRaw)
	if !expiresAt.IsZero() && !now.Before(expiresAt) {
		return ErrDeviceExpired
	}
	if existingUser.Valid && existingUser.Int64 == userID &&
		approvedAt.Valid && strings.TrimSpace(approvedAt.String) != "" {
		return nil
	}
	if consumedAt.Valid && strings.TrimSpace(consumedAt.String) != "" {
		return ErrDeviceInvalid
	}
	return ErrDeviceInvalid
}

// DenyDeviceAuthorization marks a pending request as denied.
func DenyDeviceAuthorization(userID int64, rawCode string) error {
	_ = userID
	code, ok := NormalizeDeviceUserCode(rawCode)
	if !ok {
		return ErrDeviceInvalid
	}
	nowSQL := formatSQLTime(time.Now().UTC())
	hash := DeviceUserCodeHash(code)

	res, err := DB.Exec(
		`UPDATE device_authorizations SET denied_at = ?
		 WHERE user_code_hash = ?
		   AND approved_at IS NULL AND consumed_at IS NULL`,
		nowSQL, hash,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}

	var expiresRaw string
	var approvedAt, deniedAt, consumedAt sql.NullString
	err = DB.QueryRow(
		`SELECT expires_at, approved_at, denied_at, consumed_at
		 FROM device_authorizations WHERE user_code_hash = ?`,
		hash,
	).Scan(&expiresRaw, &approvedAt, &deniedAt, &consumedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDeviceNotFound
	}
	if err != nil {
		return err
	}
	if deniedAt.Valid && strings.TrimSpace(deniedAt.String) != "" {
		return nil
	}
	expiresAt, _ := parseTime(expiresRaw)
	if !expiresAt.IsZero() && !time.Now().UTC().Before(expiresAt) {
		return ErrDeviceExpired
	}
	return ErrDeviceInvalid
}

func devicePollFailure(deviceCodeHash string, now time.Time) error {
	var expiresRaw string
	var userID sql.NullInt64
	var approvedAt, deniedAt, consumedAt sql.NullString
	err := DB.QueryRow(
		`SELECT expires_at, user_id, approved_at, denied_at, consumed_at
		 FROM device_authorizations WHERE device_code_hash = ?`,
		deviceCodeHash,
	).Scan(&expiresRaw, &userID, &approvedAt, &deniedAt, &consumedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDeviceInvalid
	}
	if err != nil {
		return err
	}
	expiresAt, _ := parseTime(expiresRaw)
	if !expiresAt.IsZero() && !now.Before(expiresAt) {
		return ErrDeviceExpired
	}
	if deniedAt.Valid && strings.TrimSpace(deniedAt.String) != "" {
		return ErrDeviceDenied
	}
	if consumedAt.Valid && strings.TrimSpace(consumedAt.String) != "" {
		return ErrDeviceInvalid
	}
	if !approvedAt.Valid || strings.TrimSpace(approvedAt.String) == "" || !userID.Valid {
		return ErrDevicePending
	}
	return ErrDeviceInvalid
}

// PollDeviceAuthorization exchanges an approved request for a normal session.
// The request is consumed atomically so it can only succeed once.
func PollDeviceAuthorization(deviceCode string) (*DeviceToken, error) {
	if strings.TrimSpace(deviceCode) == "" {
		return nil, ErrDeviceInvalid
	}
	hash := DeviceCodeHash(deviceCode)
	now := time.Now().UTC()
	pruneDeviceAuthorizations(now)

	var expiresRaw, deviceName string
	var userID sql.NullInt64
	var approvedAt, deniedAt, consumedAt sql.NullString
	err := DB.QueryRow(
		`SELECT user_id, approved_at, denied_at, consumed_at, expires_at, device_name
		 FROM device_authorizations WHERE device_code_hash = ?`,
		hash,
	).Scan(&userID, &approvedAt, &deniedAt, &consumedAt, &expiresRaw, &deviceName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrDeviceInvalid
	}
	if err != nil {
		return nil, err
	}
	expiresAt, err := parseTime(expiresRaw)
	if err != nil {
		return nil, ErrDeviceInvalid
	}
	if !now.Before(expiresAt) {
		return nil, ErrDeviceExpired
	}
	if consumedAt.Valid && strings.TrimSpace(consumedAt.String) != "" {
		return nil, ErrDeviceInvalid
	}
	if deniedAt.Valid && strings.TrimSpace(deniedAt.String) != "" {
		return nil, ErrDeviceDenied
	}
	if !approvedAt.Valid || strings.TrimSpace(approvedAt.String) == "" || !userID.Valid {
		return nil, ErrDevicePending
	}

	nowSQL := formatSQLTime(now)
	res, err := DB.Exec(
		`UPDATE device_authorizations SET consumed_at = ?
		 WHERE device_code_hash = ?
		   AND user_id IS NOT NULL AND approved_at IS NOT NULL
		   AND denied_at IS NULL AND consumed_at IS NULL
		   AND expires_at > ?`,
		nowSQL, hash, nowSQL,
	)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, devicePollFailure(hash, now)
	}

	user, err := GetUserByID(userID.Int64)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrDeviceInvalid
		}
		return nil, err
	}
	session, err := CreateUserSession(user.ID)
	if err != nil {
		return nil, err
	}
	if _, err := DB.Exec("UPDATE user_sessions SET auth_method = 'device' WHERE token = ?", session.Token); err != nil {
		DeleteUserSession(session.Token)
		return nil, err
	}
	return &DeviceToken{
		Token:      session.Token,
		ExpiresAt:  session.ExpiresAt,
		User:       user,
		DeviceName: deviceName,
	}, nil
}
