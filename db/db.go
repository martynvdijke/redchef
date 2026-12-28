package db

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	_ "modernc.org/sqlite"
)

type Post struct {
	ID          int64      `json:"id"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	MediaType   string     `json:"media_type"`
	Filename    string     `json:"filename"`
	Thumbnail   string     `json:"thumbnail"`
	Locked      bool       `json:"locked"`
	Processing  bool       `json:"processing"`
	CreatedAt   time.Time  `json:"created_at"`
	Recipe      RecipeData `json:"recipe"`
	Tags        []string   `json:"tags,omitempty"`
	Status      string     `json:"status"`
	ScheduledAt *time.Time `json:"scheduled_at,omitempty"`
}

// Post lifecycle states.
const (
	PostStatusDraft     = "draft"
	PostStatusPublished = "published"
)

// publicPostWhere is the lazy-scheduling visibility predicate: only
// published posts whose schedule (if any) has come due. Applied to every
// public read; there is no background publisher.
const publicPostWhere = "status = 'published' AND (scheduled_at IS NULL OR scheduled_at <= datetime('now'))"

// IsVisible reports whether a post is publicly visible right now.
func (p *Post) IsVisible() bool {
	if p.Status != PostStatusPublished {
		return false
	}
	return p.ScheduledAt == nil || !p.ScheduledAt.After(time.Now().UTC())
}

type User struct {
	ID           int64     `json:"id"`
	Username     string    `json:"-"`
	Email        string    `json:"email"`
	PasswordHash string    `json:"-"`
	Role         string    `json:"role"`
	Paid         bool      `json:"paid"`
	CreatedAt    time.Time `json:"created_at"`
}

type AnalyticsSettings struct {
	ID              int64     `json:"id"`
	UmamiScriptURL  string    `json:"umami_script_url"`
	UmamiWebsiteID  string    `json:"umami_website_id"`
	TrackingEnabled bool      `json:"tracking_enabled"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type EmailSettings struct {
	ID          int64     `json:"id"`
	SMTPHost    string    `json:"smtp_host"`
	SMTPPort    int       `json:"smtp_port"`
	Username    string    `json:"username"`
	Password    string    `json:"password"`
	FromAddr    string    `json:"from_addr"`
	Encryption  string    `json:"encryption"`
	GotifyURL   string    `json:"gotify_url"`
	GotifyToken string    `json:"gotify_token"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type Comment struct {
	ID        int64     `json:"id"`
	PostID    int64     `json:"post_id"`
	UserID    int64     `json:"user_id"`
	Username  string    `json:"username"`
	ParentID  *int64    `json:"parent_id,omitempty"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

type Favourite struct {
	ID        int64     `json:"id"`
	UserID    int64     `json:"user_id"`
	PostID    int64     `json:"post_id"`
	CreatedAt time.Time `json:"created_at"`
}

type Tip struct {
	ID          int64     `json:"id"`
	UserID      int64     `json:"user_id"`
	PostID      int64     `json:"post_id"`
	AmountCents int       `json:"amount_cents"`
	CreatedAt   time.Time `json:"created_at"`
}

type PostLink struct {
	ID           int64  `json:"id"`
	PostID       int64  `json:"post_id"`
	LinkedPostID int64  `json:"linked_post_id"`
	LinkedTitle  string `json:"linked_title,omitempty"`
	OrderIndex   int    `json:"order_index"`
}

type Session struct {
	ID        int64     `json:"id"`
	Token     string    `json:"token"`
	UserID    int64     `json:"user_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

type UserSession struct {
	ID        int64     `json:"id"`
	Token     string    `json:"token"`
	UserID    int64     `json:"user_id"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type PasswordReset struct {
	ID        int64
	UserID    int64
	TokenHash string
	ExpiresAt time.Time
	Used      bool
	CreatedAt time.Time
}

var DB *sql.DB

func Init(dbPath string) error {
	var err error
	// Use DSN with pragmas so they apply to every connection from the pool
	dsn := dbPath + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	DB, err = sql.Open("sqlite", dsn)
	if err != nil {
		return fmt.Errorf("open db: %w", err)
	}

	// SQLite is not designed for concurrent writes from multiple connections.
	// Limit the pool to 1 to prevent WAL visibility races across connections.
	DB.SetMaxOpenConns(1)

	if err := migrate(); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}

	return nil
}

func migrate() error {
	_, err := DB.Exec(`
		CREATE TABLE IF NOT EXISTS users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			username TEXT UNIQUE NOT NULL,
			password_hash TEXT NOT NULL,
			email TEXT DEFAULT '',
			role TEXT DEFAULT 'normal',
			paid INTEGER DEFAULT 0,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS posts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			title TEXT NOT NULL,
			description TEXT DEFAULT '',
			media_type TEXT NOT NULL,
			filename TEXT NOT NULL,
			thumbnail TEXT DEFAULT '',
			locked INTEGER DEFAULT 1,
			processing INTEGER DEFAULT 0,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS sessions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			token TEXT UNIQUE NOT NULL,
			user_id INTEGER NOT NULL,
			expires_at DATETIME NOT NULL,
			FOREIGN KEY (user_id) REFERENCES users(id)
		);

		CREATE TABLE IF NOT EXISTS user_sessions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			token TEXT UNIQUE NOT NULL,
			user_id INTEGER NOT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			expires_at DATETIME,
			FOREIGN KEY (user_id) REFERENCES users(id)
		);

		CREATE TABLE IF NOT EXISTS mobile_auth_codes (
			code_hash TEXT PRIMARY KEY,
			user_id INTEGER NOT NULL,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			expires_at DATETIME NOT NULL,
			used_at DATETIME,
			FOREIGN KEY (user_id) REFERENCES users(id)
		);

		CREATE TABLE IF NOT EXISTS device_authorizations (
			device_code_hash TEXT PRIMARY KEY,
			user_code_hash TEXT NOT NULL UNIQUE,
			device_name TEXT NOT NULL DEFAULT '',
			ip TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL,
			expires_at DATETIME NOT NULL,
			user_id INTEGER NULL,
			approved_at DATETIME NULL,
			denied_at DATETIME NULL,
			consumed_at DATETIME NULL
		);

		CREATE INDEX IF NOT EXISTS idx_device_authorizations_expires_at ON device_authorizations(expires_at);

		CREATE TABLE IF NOT EXISTS analytics_settings (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			umami_script_url TEXT NOT NULL DEFAULT '',
			umami_website_id TEXT NOT NULL DEFAULT '',
			tracking_enabled INTEGER NOT NULL DEFAULT 0,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS comments (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			post_id INTEGER NOT NULL,
			user_id INTEGER NOT NULL,
			parent_id INTEGER,
			body TEXT NOT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (post_id) REFERENCES posts(id),
			FOREIGN KEY (user_id) REFERENCES users(id),
			FOREIGN KEY (parent_id) REFERENCES comments(id)
		);

		CREATE TABLE IF NOT EXISTS favourites (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL,
			post_id INTEGER NOT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(user_id, post_id),
			FOREIGN KEY (user_id) REFERENCES users(id),
			FOREIGN KEY (post_id) REFERENCES posts(id)
		);

		CREATE TABLE IF NOT EXISTS tips (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL,
			post_id INTEGER NOT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (user_id) REFERENCES users(id),
			FOREIGN KEY (post_id) REFERENCES posts(id)
		);

		CREATE TABLE IF NOT EXISTS post_links (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			post_id INTEGER NOT NULL,
			linked_post_id INTEGER NOT NULL,
			order_index INTEGER DEFAULT 0,
			FOREIGN KEY (post_id) REFERENCES posts(id),
			FOREIGN KEY (linked_post_id) REFERENCES posts(id)
		);

		CREATE TABLE IF NOT EXISTS purchases (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL,
			post_id INTEGER NOT NULL,
			price_cents INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(user_id, post_id),
			FOREIGN KEY (user_id) REFERENCES users(id),
			FOREIGN KEY (post_id) REFERENCES posts(id)
		);

		CREATE TABLE IF NOT EXISTS email_settings (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			smtp_host TEXT NOT NULL DEFAULT '',
			smtp_port INTEGER NOT NULL DEFAULT 587,
			username TEXT NOT NULL DEFAULT '',
			password TEXT NOT NULL DEFAULT '',
			from_addr TEXT NOT NULL DEFAULT '',
			encryption TEXT NOT NULL DEFAULT 'tls',
			gotify_url TEXT NOT NULL DEFAULT '',
			gotify_token TEXT NOT NULL DEFAULT '',
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS password_resets (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL,
			token_hash TEXT UNIQUE NOT NULL,
			expires_at DATETIME NOT NULL,
			used INTEGER DEFAULT 0,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (user_id) REFERENCES users(id)
		);

		CREATE TABLE IF NOT EXISTS tags (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT UNIQUE COLLATE NOCASE NOT NULL
		);

		CREATE TABLE IF NOT EXISTS post_tags (
			post_id INTEGER NOT NULL,
			tag_id INTEGER NOT NULL,
			UNIQUE(post_id, tag_id),
			FOREIGN KEY (post_id) REFERENCES posts(id),
			FOREIGN KEY (tag_id) REFERENCES tags(id)
		);

		CREATE TABLE IF NOT EXISTS api_tokens (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			token_hash TEXT UNIQUE NOT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			last_used_at DATETIME,
			expires_at DATETIME,
			revoked_at DATETIME,
			FOREIGN KEY (user_id) REFERENCES users(id)
		);

		CREATE TABLE IF NOT EXISTS notification_settings (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			enabled INTEGER NOT NULL DEFAULT 1,
			new_post_enabled INTEGER NOT NULL DEFAULT 1,
			web_push_enabled INTEGER NOT NULL DEFAULT 0,
			fcm_enabled INTEGER NOT NULL DEFAULT 0,
			vapid_public_key TEXT NOT NULL DEFAULT '',
			vapid_private_key TEXT NOT NULL DEFAULT '',
			vapid_subject TEXT NOT NULL DEFAULT '',
			fcm_project_id TEXT NOT NULL DEFAULT '',
			fcm_client_email TEXT NOT NULL DEFAULT '',
			fcm_private_key TEXT NOT NULL DEFAULT '',
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS notification_prefs (
			user_id INTEGER PRIMARY KEY,
			new_posts INTEGER NOT NULL DEFAULT 1,
			email INTEGER NOT NULL DEFAULT 1,
			push INTEGER NOT NULL DEFAULT 1,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (user_id) REFERENCES users(id)
		);

		CREATE TABLE IF NOT EXISTS device_tokens (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL,
			token TEXT UNIQUE NOT NULL,
			platform TEXT NOT NULL DEFAULT 'android',
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (user_id) REFERENCES users(id)
		);

		CREATE TABLE IF NOT EXISTS web_push_subscriptions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL,
			endpoint TEXT UNIQUE NOT NULL,
			p256dh TEXT NOT NULL,
			auth TEXT NOT NULL,
			user_agent TEXT NOT NULL DEFAULT '',
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (user_id) REFERENCES users(id)
		);

		CREATE INDEX IF NOT EXISTS idx_device_tokens_user ON device_tokens(user_id);
		CREATE INDEX IF NOT EXISTS idx_web_push_subscriptions_user ON web_push_subscriptions(user_id);

		CREATE TABLE IF NOT EXISTS audit_log (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			actor_type TEXT NOT NULL DEFAULT 'anonymous',
			actor_id TEXT NOT NULL DEFAULT '',
			actor_username TEXT NOT NULL DEFAULT '',
			actor_role TEXT NOT NULL DEFAULT '',
			auth_method TEXT NOT NULL DEFAULT 'none',
			ip TEXT NOT NULL DEFAULT '',
			user_agent TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL,
			entity_type TEXT NOT NULL DEFAULT '',
			entity_id TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL DEFAULT '',
			metadata TEXT NOT NULL DEFAULT '{}',
			outcome TEXT NOT NULL DEFAULT 'success',
			http_status INTEGER NOT NULL DEFAULT 0
		);

		CREATE INDEX IF NOT EXISTS idx_audit_log_created_at ON audit_log(created_at);
		CREATE INDEX IF NOT EXISTS idx_audit_log_actor_username ON audit_log(actor_username);
		CREATE INDEX IF NOT EXISTS idx_audit_log_actor_id ON audit_log(actor_id);
		CREATE INDEX IF NOT EXISTS idx_audit_log_action ON audit_log(action);
		CREATE INDEX IF NOT EXISTS idx_audit_log_entity ON audit_log(entity_type, entity_id);
		CREATE INDEX IF NOT EXISTS idx_audit_log_ip ON audit_log(ip);
	`)

	// Migrate existing tables: add columns that may be missing on upgraded DBs
	migrateAddColumn("users", "email", "TEXT DEFAULT ''")
	migrateAddColumn("users", "role", "TEXT DEFAULT 'normal'")
	migrateAddColumn("users", "paid", "INTEGER DEFAULT 0")
	migrateAddColumn("users", "created_at", "DATETIME DEFAULT CURRENT_TIMESTAMP")
	migrateAddColumn("tips", "amount_cents", "INTEGER NOT NULL DEFAULT 0")
	migrateAddColumn("email_settings", "gotify_url", "TEXT NOT NULL DEFAULT ''")
	migrateAddColumn("email_settings", "gotify_token", "TEXT NOT NULL DEFAULT ''")
	migrateAddColumn("posts", "recipe_json", "TEXT NOT NULL DEFAULT ''")
	migrateAddColumn("posts", "status", "TEXT NOT NULL DEFAULT 'published'")
	migrateAddColumn("posts", "scheduled_at", "DATETIME")
	// SQLite cannot ADD COLUMN with UNIQUE; idx_users_oidc_sub below enforces it.
	migrateAddColumn("users", "oidc_sub", "TEXT DEFAULT NULL")
	migrateAddColumn("user_sessions", "auth_method", "TEXT DEFAULT 'password'")
	migrateAddColumn("device_authorizations", "denied_at", "DATETIME NULL")
	migrateAddColumn("user_sessions", "oidc_sub", "TEXT DEFAULT ''")
	migrateAddColumn("user_sessions", "expires_at", "DATETIME")
	migrateAddColumn("sessions", "expires_at", "DATETIME")
	migrateSessionExpiries()

	if _, err := DB.Exec(`CREATE INDEX IF NOT EXISTS idx_mobile_auth_codes_expires ON mobile_auth_codes(expires_at)`); err != nil {
		log.Printf("[db] create idx_mobile_auth_codes_expires: %v", err)
	}

	if _, err := DB.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_users_oidc_sub ON users(oidc_sub)`); err != nil {
		log.Printf("[db] create idx_users_oidc_sub: %v", err)
	}
	if _, err := DB.Exec(`CREATE INDEX IF NOT EXISTS idx_users_email ON users(email)`); err != nil {
		log.Printf("[db] create idx_users_email: %v", err)
	}

	// Seed default email settings row if table is empty
	var emailCount int
	DB.QueryRow("SELECT COUNT(*) FROM email_settings").Scan(&emailCount)
	if emailCount == 0 {
		DB.Exec("INSERT INTO email_settings (smtp_host, smtp_port, username, password, from_addr, encryption, gotify_url, gotify_token) VALUES ('', 587, '', '', '', 'tls', '', '')")
	}

	// Seed default analytics settings row if table is empty
	var count int
	DB.QueryRow("SELECT COUNT(*) FROM analytics_settings").Scan(&count)
	if count == 0 {
		_, err = DB.Exec("INSERT INTO analytics_settings (umami_script_url, umami_website_id, tracking_enabled) VALUES ('', '', 0)")
		if err != nil {
			return err
		}
	}

	// Notification settings are a singleton row (id = 1), like analytics.
	if _, err := DB.Exec("INSERT OR IGNORE INTO notification_settings (id) VALUES (1)"); err != nil {
		return err
	}

	// Migrate existing users: set first user as admin if no roles set
	var adminCount int
	DB.QueryRow("SELECT COUNT(*) FROM users WHERE role != 'normal'").Scan(&adminCount)
	if adminCount == 0 {
		// Get first user, set as admin + paid
		DB.Exec("UPDATE users SET role = 'admin', paid = 1 WHERE id = (SELECT id FROM users ORDER BY id ASC LIMIT 1)")
		// Set email from username for all users missing email
		DB.Exec("UPDATE users SET email = username || '@local' WHERE email = '' OR email IS NULL")
	}

	return err
}

// ── User Queries ──

func HasUsers() (bool, error) {
	var count int
	err := DB.QueryRow("SELECT COUNT(*) FROM users").Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func CreateUser(email, password string) (int64, error) {
	hash, err := hashPassword(password)
	if err != nil {
		return 0, err
	}

	// Determine role: first user = admin, rest = normal
	var count int
	DB.QueryRow("SELECT COUNT(*) FROM users").Scan(&count)
	role := "normal"
	paid := 0
	if count == 0 {
		role = "admin"
		paid = 1
	}

	res, err := DB.Exec(
		"INSERT INTO users (username, password_hash, email, role, paid) VALUES (?, ?, ?, ?, ?)",
		email, hash, email, role, paid,
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// EnsureDemoUser creates or repairs the shared demo account.
// Returns whether a new account was created.
//
// The demo account is advertised publicly so store reviewers and visitors can
// try the app. It is deliberately never an admin: an admin account is left
// untouched and reported as an error, and on a fresh install (no users yet)
// nothing is created so the first real account still completes setup.
func EnsureDemoUser(email, password string) (bool, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return false, errors.New("demo email is required")
	}
	if password == "" {
		return false, errors.New("demo password is required")
	}
	if len(password) < 6 {
		return false, errors.New("demo password must be at least 6 characters")
	}

	user, err := GetUserByEmail(email)
	if err == nil {
		// Only repair the demo row. Refuse to take over an admin or a real
		// member account that happens to use the configured demo address.
		if user.Role != "demo" {
			return false, fmt.Errorf("refusing to convert %q account into the demo account", user.Role)
		}
		if _, err := DB.Exec(
			"UPDATE users SET username = ?, role = 'demo', paid = 1 WHERE id = ?",
			email, user.ID,
		); err != nil {
			return false, err
		}
		if !CheckPassword(password, user.PasswordHash) {
			if err := UpdateUserPassword(user.ID, password); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}

	// On a fresh install the next account created must be the first admin, so
	// never let the demo seed claim that slot.
	var count int
	if err := DB.QueryRow("SELECT COUNT(*) FROM users").Scan(&count); err != nil {
		return false, err
	}
	if count == 0 {
		return false, nil
	}

	hash, err := hashPassword(password)
	if err != nil {
		return false, err
	}
	if _, err := DB.Exec(
		"INSERT INTO users (username, password_hash, email, role, paid) VALUES (?, ?, ?, 'demo', 1)",
		email, hash, email,
	); err != nil {
		return false, err
	}
	return true, nil
}

func GetUserByEmail(email string) (*User, error) {
	u := &User{}
	var paidInt int
	var createdAt string
	err := DB.QueryRow(
		"SELECT id, email, password_hash, role, paid, created_at FROM users WHERE email = ?",
		email,
	).Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Role, &paidInt, &createdAt)
	if err != nil {
		return nil, err
	}
	u.Paid = paidInt == 1
	u.CreatedAt, _ = parseTime(createdAt)
	return u, nil
}

func GetUserByUsername(username string) (*User, error) {
	u := &User{}
	var paidInt int
	var createdAt string
	err := DB.QueryRow(
		"SELECT id, email, password_hash, role, paid, created_at FROM users WHERE username = ?",
		username,
	).Scan(&u.ID, &u.Email, &u.PasswordHash, &u.Role, &paidInt, &createdAt)
	if err != nil {
		return nil, err
	}
	u.Paid = paidInt == 1
	u.CreatedAt, _ = parseTime(createdAt)
	return u, nil
}

func GetUserByID(id int64) (*User, error) {
	u := &User{}
	var paidInt int
	var createdAt string
	err := DB.QueryRow(
		"SELECT id, username, email, password_hash, role, paid, created_at FROM users WHERE id = ?",
		id,
	).Scan(&u.ID, &u.Username, &u.Email, &u.PasswordHash, &u.Role, &paidInt, &createdAt)
	if err != nil {
		return nil, err
	}
	u.Paid = paidInt == 1
	u.CreatedAt, _ = parseTime(createdAt)
	return u, nil
}

func ListUsers() ([]User, error) {
	rows, err := DB.Query("SELECT id, email, role, paid, created_at FROM users ORDER BY created_at DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []User
	for rows.Next() {
		var u User
		var paidInt int
		var createdAt string
		err := rows.Scan(&u.ID, &u.Email, &u.Role, &paidInt, &createdAt)
		if err != nil {
			return nil, err
		}
		u.Paid = paidInt == 1
		u.CreatedAt, _ = parseTime(createdAt)
		users = append(users, u)
	}
	return users, nil
}

func UpdateUserEmail(id int64, email string) error {
	_, err := DB.Exec("UPDATE users SET email = ? WHERE id = ?", email, id)
	return err
}

func UpdateUserRole(id int64, role string) error {
	res, err := DB.Exec("UPDATE users SET role = ? WHERE id = ?", role, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func UpdateUserPaid(id int64, paid bool) error {
	paidInt := 0
	if paid {
		paidInt = 1
	}
	_, err := DB.Exec("UPDATE users SET paid = ? WHERE id = ?", paidInt, id)
	return err
}

// Account deletion errors are exported so HTTP handlers can map them to
// distinct status codes instead of string-matching.
var (
	ErrLastAdmin    = errors.New("cannot delete the last admin user")
	ErrUserNotFound = errors.New("user not found")
)

// DeleteUser removes an account and every row that belongs to it. Credentials
// (sessions, API tokens, password-reset tokens) are revoked first; comments,
// favourites, tips, purchases and resets are then deleted in the same
// transaction. There is no foreign-key cascade in SQLite by default, so doing
// this here prevents orphaned personal data after an account closes.
//
// Comments this user wrote are removed with the account, and replies to them
// are promoted to top-level comments so other people's messages stay visible.
// Tips and purchases are records of the mock iDEAL flow: no money is ever
// charged, so no financial-retention obligation applies and they are deleted.
//
// The last remaining admin cannot be deleted.
func DeleteUser(id int64) error {
	tx, err := DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var role string
	if err := tx.QueryRow("SELECT role FROM users WHERE id = ?", id).Scan(&role); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUserNotFound
		}
		return err
	}
	if role == "admin" {
		var otherAdmins int
		if err := tx.QueryRow("SELECT COUNT(*) FROM users WHERE role = 'admin' AND id != ?", id).Scan(&otherAdmins); err != nil {
			return err
		}
		if otherAdmins == 0 {
			return ErrLastAdmin
		}
	}

	// Revoke every credential first, still inside the transaction.
	steps := []string{
		"DELETE FROM user_sessions WHERE user_id = ?",
		"DELETE FROM sessions WHERE user_id = ?",
		"DELETE FROM mobile_auth_codes WHERE user_id = ?",
		"DELETE FROM device_authorizations WHERE user_id = ?",
		"DELETE FROM api_tokens WHERE user_id = ?",
		"DELETE FROM password_resets WHERE user_id = ?",
		// Keep other users' replies visible when their parent comment goes.
		"UPDATE comments SET parent_id = NULL WHERE parent_id IN (SELECT id FROM comments WHERE user_id = ?)",
		"DELETE FROM comments WHERE user_id = ?",
		"DELETE FROM favourites WHERE user_id = ?",
		"DELETE FROM tips WHERE user_id = ?",
		"DELETE FROM purchases WHERE user_id = ?",
		"DELETE FROM notification_prefs WHERE user_id = ?",
		"DELETE FROM device_tokens WHERE user_id = ?",
		"DELETE FROM web_push_subscriptions WHERE user_id = ?",
		"DELETE FROM users WHERE id = ?",
	}
	for _, q := range steps {
		if _, err := tx.Exec(q, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ── User Sessions ──

func sessionExpiry(raw sql.NullString, now time.Time, ttl time.Duration) (time.Time, bool) {
	if !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return now.Add(ttl), true
	}
	exp, err := parseTime(raw.String)
	if err != nil {
		return now.Add(ttl), true
	}
	return exp, false
}

func CreateUserSession(userID int64) (*UserSession, error) {
	token := generateToken(32)
	now := time.Now().UTC()
	expiresAt := now.Add(SessionTTL())
	_, err := DB.Exec(
		"INSERT INTO user_sessions (token, user_id, created_at, expires_at) VALUES (?, ?, ?, ?)",
		token, userID, formatSQLTime(now), formatSQLTime(expiresAt),
	)
	if err != nil {
		return nil, err
	}
	return &UserSession{
		Token:     token,
		UserID:    userID,
		CreatedAt: now,
		ExpiresAt: expiresAt,
	}, nil
}

func GetUserSession(token string) (*UserSession, error) {
	s := &UserSession{}
	var createdAt string
	var expiresRaw sql.NullString
	err := DB.QueryRow(
		"SELECT id, token, user_id, created_at, expires_at FROM user_sessions WHERE token = ?",
		token,
	).Scan(&s.ID, &s.Token, &s.UserID, &createdAt, &expiresRaw)
	if err != nil {
		return nil, err
	}
	s.CreatedAt, _ = parseTime(createdAt)

	ttl := SessionTTL()
	now := time.Now().UTC()
	expiresAt, missing := sessionExpiry(expiresRaw, now, ttl)
	// Legacy sessions created before expires_at existed keep working and get
	// a fresh TTL from now.
	if missing {
		if _, err := DB.Exec("UPDATE user_sessions SET expires_at = ? WHERE id = ?", formatSQLTime(expiresAt), s.ID); err != nil {
			log.Printf("[db] backfill user_sessions expiry: %v", err)
		}
	}
	if !now.Before(expiresAt) {
		DB.Exec("DELETE FROM user_sessions WHERE id = ?", s.ID)
		return nil, sql.ErrNoRows
	}
	// Sliding expiration: extend once less than half the TTL remains.
	if expiresAt.Sub(now) < ttl/2 {
		newExpiry := now.Add(ttl)
		if _, err := DB.Exec("UPDATE user_sessions SET expires_at = ? WHERE id = ?", formatSQLTime(newExpiry), s.ID); err == nil {
			expiresAt = newExpiry
		}
	}
	s.ExpiresAt = expiresAt
	return s, nil
}

func DeleteUserSession(token string) error {
	_, err := DB.Exec("DELETE FROM user_sessions WHERE token = ?", token)
	return err
}

// ── Admin Sessions (legacy) ──

func CreateSession(userID int64) (*Session, error) {
	token := generateToken(32)
	expiresAt := time.Now().UTC().Add(SessionTTL())

	_, err := DB.Exec(
		"INSERT INTO sessions (token, user_id, expires_at) VALUES (?, ?, ?)",
		token, userID, formatSQLTime(expiresAt),
	)
	if err != nil {
		return nil, err
	}

	return &Session{
		Token:     token,
		UserID:    userID,
		ExpiresAt: expiresAt,
	}, nil
}

func GetSession(token string) (*Session, error) {
	s := &Session{}
	var expiresRaw sql.NullString
	err := DB.QueryRow(
		"SELECT id, token, user_id, expires_at FROM sessions WHERE token = ?",
		token,
	).Scan(&s.ID, &s.Token, &s.UserID, &expiresRaw)
	if err != nil {
		return nil, err
	}

	ttl := SessionTTL()
	now := time.Now().UTC()
	expiresAt, missing := sessionExpiry(expiresRaw, now, ttl)
	if missing {
		if _, err := DB.Exec("UPDATE sessions SET expires_at = ? WHERE id = ?", formatSQLTime(expiresAt), s.ID); err != nil {
			log.Printf("[db] backfill sessions expiry: %v", err)
		}
	}
	if !now.Before(expiresAt) {
		DB.Exec("DELETE FROM sessions WHERE id = ?", s.ID)
		return nil, sql.ErrNoRows
	}
	if expiresAt.Sub(now) < ttl/2 {
		newExpiry := now.Add(ttl)
		if _, err := DB.Exec("UPDATE sessions SET expires_at = ? WHERE id = ?", formatSQLTime(newExpiry), s.ID); err == nil {
			expiresAt = newExpiry
		}
	}
	s.ExpiresAt = expiresAt
	return s, nil
}

func DeleteSession(token string) error {
	_, err := DB.Exec("DELETE FROM sessions WHERE token = ?", token)
	return err
}

// ── Password Resets ──

// GenerateResetToken returns a fresh raw token plus its SHA-256 hash.
// Only the hash is ever stored, so a DB leak doesn't expose usable tokens.
func GenerateResetToken() (raw, tokenHash string) {
	raw = generateToken(32)
	return raw, sha256Hash(raw)
}

// HashToken hashes a raw reset token for lookup against stored hashes.
func HashToken(token string) string {
	return sha256Hash(token)
}

// CreatePasswordReset stores a reset token hash for a user, discarding any
// previous resets for that user as well as all globally expired resets.
func CreatePasswordReset(userID int64, tokenHash string, expiresAt time.Time) error {
	DB.Exec("DELETE FROM password_resets WHERE user_id = ? OR expires_at < datetime('now')", userID)
	_, err := DB.Exec(
		"INSERT INTO password_resets (user_id, token_hash, expires_at) VALUES (?, ?, ?)",
		userID, tokenHash, expiresAt,
	)
	return err
}

// GetPasswordReset returns a valid (unused, unexpired) reset for a token hash.
// Expired or already-used resets are deleted on sight.
func GetPasswordReset(tokenHash string) (*PasswordReset, error) {
	p := &PasswordReset{}
	var usedInt int
	var expiresAt, createdAt string
	err := DB.QueryRow(
		"SELECT id, user_id, token_hash, expires_at, used, created_at FROM password_resets WHERE token_hash = ?",
		tokenHash,
	).Scan(&p.ID, &p.UserID, &p.TokenHash, &expiresAt, &usedInt, &createdAt)
	if err != nil {
		return nil, err
	}
	p.Used = usedInt == 1
	p.ExpiresAt, _ = parseTime(expiresAt)
	p.CreatedAt, _ = parseTime(createdAt)
	if p.Used || time.Now().After(p.ExpiresAt) {
		DB.Exec("DELETE FROM password_resets WHERE id = ?", p.ID)
		return nil, sql.ErrNoRows
	}
	return p, nil
}

// ConsumePasswordReset marks a reset as used so it can't be replayed.
func ConsumePasswordReset(tokenHash string) error {
	_, err := DB.Exec("UPDATE password_resets SET used = 1 WHERE token_hash = ?", tokenHash)
	return err
}

// UpdateUserPassword hashes and stores a new password for a user.
func UpdateUserPassword(userID int64, password string) error {
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	_, err = DB.Exec("UPDATE users SET password_hash = ? WHERE id = ?", hash, userID)
	return err
}

// DeleteUserSessionsForUser invalidates every session a user holds.
func DeleteUserSessionsForUser(userID int64) error {
	if _, err := DB.Exec("DELETE FROM user_sessions WHERE user_id = ?", userID); err != nil {
		return err
	}
	_, err := DB.Exec("DELETE FROM sessions WHERE user_id = ?", userID)
	return err
}

// ── Posts ──

// PostFilter composes the post list query. Q/Tag/Limit/Offset extend the
// original sort/type/date filters; pagination is opt-in via Limit > 0.
//
// Visibility: filters default to publicly-visible posts only. Admin callers
// opt out with IncludeUnpublished, or narrow with Status ("draft" /
// "published", includes not-yet-due scheduled posts).
type PostFilter struct {
	Sort     string
	Type     string
	DateFrom string
	DateTo   string
	Q        string
	Tag      string
	Limit    int
	Offset   int

	Status             string
	IncludeUnpublished bool
}

// applyVisibility appends the status condition for this filter.
func (f *PostFilter) applyVisibility(conditions []string, args []interface{}) ([]string, []interface{}) {
	switch {
	case f.Status != "":
		conditions = append(conditions, "status = ?")
		args = append(args, f.Status)
	case !f.IncludeUnpublished:
		conditions = append(conditions, publicPostWhere)
	}
	return conditions, args
}

func GetPosts(filter *PostFilter) ([]Post, error) {
	query := "SELECT " + postColumns + " FROM posts"
	var conditions []string
	var args []interface{}

	if filter != nil {
		conditions, args = filter.applyVisibility(conditions, args)
		if filter.Type == "photo" || filter.Type == "video" {
			conditions = append(conditions, "media_type = ?")
			args = append(args, filter.Type)
		}
		if filter.DateFrom != "" {
			conditions = append(conditions, "created_at >= ?")
			args = append(args, filter.DateFrom)
		}
		if filter.DateTo != "" {
			conditions = append(conditions, "created_at <= ?")
			args = append(args, filter.DateTo+" 23:59:59")
		}
		if filter.Q != "" {
			like := likePattern(filter.Q)
			conditions = append(conditions,
				`(title LIKE ? ESCAPE '\' OR description LIKE ? ESCAPE '\' OR recipe_json LIKE ? ESCAPE '\')`)
			args = append(args, like, like, like)
		}
		if filter.Tag != "" {
			conditions = append(conditions, `id IN (
				SELECT pt.post_id FROM post_tags pt
				JOIN tags t ON pt.tag_id = t.id
				WHERE t.name = ?)`)
			args = append(args, filter.Tag)
		}
	}

	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}

	orderBy := "ORDER BY created_at DESC, id DESC"
	if filter != nil && filter.Sort == "oldest" {
		orderBy = "ORDER BY created_at ASC, id ASC"
	}
	query += " " + orderBy

	// Pagination is opt-in via Limit > 0 so existing callers (feed, admin
	// list) keep receiving the full result set.
	if filter != nil && filter.Limit > 0 {
		query += " LIMIT ? OFFSET ?"
		offset := filter.Offset
		if offset < 0 {
			offset = 0
		}
		args = append(args, filter.Limit, offset)
	}

	rows, err := DB.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var posts []Post
	for rows.Next() {
		p, err := scanPost(rows)
		if err != nil {
			return nil, err
		}
		posts = append(posts, *p)
	}
	return posts, nil
}

// CountPosts returns the total number of posts matching the filter's
// conditions, ignoring pagination. Used for the X-Total-Count header.
func CountPosts(filter *PostFilter) (int, error) {
	query := "SELECT COUNT(*) FROM posts"
	var conditions []string
	var args []interface{}

	if filter != nil {
		conditions, args = filter.applyVisibility(conditions, args)
		if filter.Type == "photo" || filter.Type == "video" {
			conditions = append(conditions, "media_type = ?")
			args = append(args, filter.Type)
		}
		if filter.DateFrom != "" {
			conditions = append(conditions, "created_at >= ?")
			args = append(args, filter.DateFrom)
		}
		if filter.DateTo != "" {
			conditions = append(conditions, "created_at <= ?")
			args = append(args, filter.DateTo+" 23:59:59")
		}
		if filter.Q != "" {
			like := likePattern(filter.Q)
			conditions = append(conditions,
				`(title LIKE ? ESCAPE '\' OR description LIKE ? ESCAPE '\' OR recipe_json LIKE ? ESCAPE '\')`)
			args = append(args, like, like, like)
		}
		if filter.Tag != "" {
			conditions = append(conditions, `id IN (
				SELECT pt.post_id FROM post_tags pt
				JOIN tags t ON pt.tag_id = t.id
				WHERE t.name = ?)`)
			args = append(args, filter.Tag)
		}
	}

	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}

	var count int
	err := DB.QueryRow(query, args...).Scan(&count)
	return count, err
}

// likePattern escapes SQL LIKE wildcards in user input and wraps it for
// substring matching.
func likePattern(q string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + replacer.Replace(q) + "%"
}

// postColumns is the canonical post column list shared by all row scans.
const postColumns = "id, title, description, media_type, filename, thumbnail, locked, processing, created_at, recipe_json, status, scheduled_at"

// scanPostInto scans post columns (order per postColumns) into p.
func scanPostInto(scanner interface {
	Scan(dest ...interface{}) error
}) (*Post, error) {
	var p Post
	var lockedInt, processingInt int
	var createdAt, recipeJSON string
	var scheduledAt sql.NullString
	if err := scanner.Scan(&p.ID, &p.Title, &p.Description, &p.MediaType, &p.Filename,
		&p.Thumbnail, &lockedInt, &processingInt, &createdAt, &recipeJSON,
		&p.Status, &scheduledAt); err != nil {
		return nil, err
	}
	p.Locked = lockedInt == 1
	p.Processing = processingInt == 1
	p.CreatedAt, _ = parseTime(createdAt)
	p.Recipe = parseRecipeJSON(recipeJSON)
	if p.Status == "" {
		p.Status = PostStatusPublished
	}
	if scheduledAt.Valid && strings.TrimSpace(scheduledAt.String) != "" {
		if t, err := parseTime(scheduledAt.String); err == nil {
			p.ScheduledAt = &t
		}
	}
	return &p, nil
}

// scanPost scans one post row (column order per postColumns).
func scanPost(rows *sql.Rows) (*Post, error) {
	return scanPostInto(rows)
}

// scanPostRow is scanPost for single-row queries.
func scanPostRow(row *sql.Row) (*Post, error) {
	return scanPostInto(row)
}

func GetPost(id int64) (*Post, error) {
	row := DB.QueryRow(
		"SELECT "+postColumns+" FROM posts WHERE id = ?",
		id,
	)
	p, err := scanPostRow(row)
	if err != nil {
		return nil, err
	}
	tags, _ := GetTagsForPost(id)
	p.Tags = tags
	return p, nil
}

func CreatePost(title, description, mediaType, filename, thumbnail string, locked bool) (*Post, error) {
	lockedInt := 0
	if locked {
		lockedInt = 1
	}

	res, err := DB.Exec(
		"INSERT INTO posts (title, description, media_type, filename, thumbnail, locked) VALUES (?, ?, ?, ?, ?, ?)",
		title, description, mediaType, filename, thumbnail, lockedInt,
	)
	if err != nil {
		return nil, err
	}

	id, _ := res.LastInsertId()
	return GetPost(id)
}

func UpdatePostLock(id int64, locked bool) (*Post, error) {
	lockedInt := 0
	if locked {
		lockedInt = 1
	}
	_, err := DB.Exec("UPDATE posts SET locked = ? WHERE id = ?", lockedInt, id)
	if err != nil {
		return nil, err
	}
	return GetPost(id)
}

// UpdatePostDetails updates the title and description of a post.
func UpdatePostDetails(id int64, title, description string) (*Post, error) {
	_, err := DB.Exec("UPDATE posts SET title = ?, description = ? WHERE id = ?", title, description, id)
	if err != nil {
		return nil, err
	}
	return GetPost(id)
}

// SetPostStatus sets the lifecycle state and optional schedule of a post.
// scheduledAt nil clears the schedule. Times are stored UTC in SQLite
// datetime format so the lazy-visibility predicate can compare them with
// datetime('now').
func SetPostStatus(postID int64, status string, scheduledAt *time.Time) error {
	if status != PostStatusDraft && status != PostStatusPublished {
		return fmt.Errorf("invalid status: %q", status)
	}
	var sched interface{}
	if scheduledAt != nil {
		sched = scheduledAt.UTC().Format("2006-01-02 15:04:05")
	}
	_, err := DB.Exec("UPDATE posts SET status = ?, scheduled_at = ? WHERE id = ?", status, sched, postID)
	return err
}

func UpdatePostProcessing(id int64, filename, thumbnail string) error {
	if DB == nil {
		return fmt.Errorf("database not initialized")
	}
	_, err := DB.Exec(
		"UPDATE posts SET filename = ?, thumbnail = ?, processing = 0 WHERE id = ?",
		filename, thumbnail, id,
	)
	return err
}

func DeletePost(id int64) error {
	// Clean up tag links so orphan tags don't linger.
	DB.Exec("DELETE FROM post_tags WHERE post_id = ?", id)
	deleteOrphanTags()
	_, err := DB.Exec("DELETE FROM posts WHERE id = ?", id)
	return err
}

// ── Analytics Settings ──

func GetAnalyticsSettings() (*AnalyticsSettings, error) {
	s := &AnalyticsSettings{}
	var enabledInt int
	var updatedAt string
	err := DB.QueryRow(
		"SELECT id, umami_script_url, umami_website_id, tracking_enabled, updated_at FROM analytics_settings WHERE id = 1",
	).Scan(&s.ID, &s.UmamiScriptURL, &s.UmamiWebsiteID, &enabledInt, &updatedAt)
	if err != nil {
		return nil, err
	}
	s.TrackingEnabled = enabledInt == 1
	s.UpdatedAt, _ = parseTime(updatedAt)
	return s, nil
}

func UpdateAnalyticsSettings(scriptURL, websiteID string, enabled bool) error {
	enabledInt := 0
	if enabled {
		enabledInt = 1
	}
	_, err := DB.Exec(
		"UPDATE analytics_settings SET umami_script_url = ?, umami_website_id = ?, tracking_enabled = ?, updated_at = datetime('now') WHERE id = 1",
		scriptURL, websiteID, enabledInt,
	)
	return err
}

// ── Migration Helpers ──

// migrateAddColumn adds a column to a table if it doesn't already exist.
// SQLite < 3.36 doesn't support IF NOT EXISTS for ALTER TABLE, so we
// ignore the "duplicate column name" error.
func migrateAddColumn(table, column, colType string) {
	_, err := DB.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, colType))
	if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		log.Printf("[db] migrate add column %s.%s: %v", table, column, err)
	}
}

// migrateSessionExpiries gives sessions that predate expiry columns a fresh
// full TTL from now, so existing logged-in clients keep working.
func migrateSessionExpiries() {
	expiresAt := formatSQLTime(time.Now().UTC().Add(SessionTTL()))
	for _, table := range []string{"user_sessions", "sessions"} {
		if _, err := DB.Exec("UPDATE "+table+" SET expires_at = ? WHERE expires_at IS NULL OR expires_at = ''", expiresAt); err != nil {
			log.Printf("[db] backfill %s.expires_at: %v", table, err)
		}
	}
}

// ── Email Settings ──

func GetEmailSettings() (*EmailSettings, error) {
	s := &EmailSettings{}
	var updatedAt string
	err := DB.QueryRow(
		"SELECT id, smtp_host, smtp_port, username, password, from_addr, encryption, gotify_url, gotify_token, updated_at FROM email_settings WHERE id = 1",
	).Scan(&s.ID, &s.SMTPHost, &s.SMTPPort, &s.Username, &s.Password, &s.FromAddr, &s.Encryption, &s.GotifyURL, &s.GotifyToken, &updatedAt)
	if err != nil {
		return nil, err
	}
	s.UpdatedAt, _ = parseTime(updatedAt)
	return s, nil
}

func UpdateEmailSettings(host string, port int, username, password, fromAddr, encryption, gotifyURL, gotifyToken string) error {
	_, err := DB.Exec(
		"UPDATE email_settings SET smtp_host = ?, smtp_port = ?, username = ?, password = ?, from_addr = ?, encryption = ?, gotify_url = ?, gotify_token = ?, updated_at = datetime('now') WHERE id = 1",
		host, port, username, password, fromAddr, encryption, gotifyURL, gotifyToken,
	)
	return err
}

// ── Comments ──

func CreateComment(postID, userID int64, parentID *int64, body string) (*Comment, error) {
	res, err := DB.Exec(
		"INSERT INTO comments (post_id, user_id, parent_id, body) VALUES (?, ?, ?, ?)",
		postID, userID, parentID, body,
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return GetComment(id)
}

func GetComment(id int64) (*Comment, error) {
	c := &Comment{}
	var parentID sql.NullInt64
	var createdAt string
	err := DB.QueryRow(`
		SELECT c.id, c.post_id, c.user_id, u.email, c.parent_id, c.body, c.created_at
		FROM comments c JOIN users u ON c.user_id = u.id
		WHERE c.id = ?`, id,
	).Scan(&c.ID, &c.PostID, &c.UserID, &c.Username, &parentID, &c.Body, &createdAt)
	if err != nil {
		return nil, err
	}
	if parentID.Valid {
		c.ParentID = &parentID.Int64
	}
	c.CreatedAt, _ = parseTime(createdAt)
	return c, nil
}

func GetCommentsByPost(postID int64) ([]Comment, error) {
	rows, err := DB.Query(`
		SELECT c.id, c.post_id, c.user_id, u.email, c.parent_id, c.body, c.created_at
		FROM comments c JOIN users u ON c.user_id = u.id
		WHERE c.post_id = ? ORDER BY c.created_at ASC`, postID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var comments []Comment
	for rows.Next() {
		var c Comment
		var parentID sql.NullInt64
		var createdAt string
		if err := rows.Scan(&c.ID, &c.PostID, &c.UserID, &c.Username, &parentID, &c.Body, &createdAt); err != nil {
			return nil, err
		}
		if parentID.Valid {
			c.ParentID = &parentID.Int64
		}
		c.CreatedAt, _ = parseTime(createdAt)
		comments = append(comments, c)
	}
	return comments, nil
}

func DeleteComment(id int64) error {
	_, err := DB.Exec("DELETE FROM comments WHERE id = ?", id)
	return err
}

// AdminComment is a comment enriched with its post title for admin listing.
type AdminComment struct {
	Comment
	PostTitle string `json:"post_title"`
}

// GetAllComments returns every comment across all posts, newest first.
func GetAllComments() ([]AdminComment, error) {
	rows, err := DB.Query(`
		SELECT c.id, c.post_id, c.user_id, u.email, c.parent_id, c.body, c.created_at, p.title
		FROM comments c
		JOIN users u ON c.user_id = u.id
		JOIN posts p ON c.post_id = p.id
		ORDER BY c.created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var comments []AdminComment
	for rows.Next() {
		var c AdminComment
		var parentID sql.NullInt64
		var createdAt string
		if err := rows.Scan(&c.ID, &c.PostID, &c.UserID, &c.Username, &parentID, &c.Body, &createdAt, &c.PostTitle); err != nil {
			return nil, err
		}
		if parentID.Valid {
			c.ParentID = &parentID.Int64
		}
		c.CreatedAt, _ = parseTime(createdAt)
		comments = append(comments, c)
	}
	return comments, nil
}

// ── Favourites ──

func GetUserFavourited(userID, postID int64) (bool, error) {
	var count int
	err := DB.QueryRow("SELECT COUNT(*) FROM favourites WHERE user_id = ? AND post_id = ?", userID, postID).Scan(&count)
	return count > 0, err
}

func GetFavouriteCount(postID int64) (int, error) {
	var count int
	err := DB.QueryRow("SELECT COUNT(*) FROM favourites WHERE post_id = ?", postID).Scan(&count)
	return count, err
}

func ToggleFavourite(userID, postID int64) (bool, error) {
	// Check if already favourited
	var id int64
	err := DB.QueryRow("SELECT id FROM favourites WHERE user_id = ? AND post_id = ?", userID, postID).Scan(&id)
	if err == nil {
		// Already favourited — remove
		_, err = DB.Exec("DELETE FROM favourites WHERE id = ?", id)
		return false, err
	}
	// Not favourited — add
	_, err = DB.Exec("INSERT INTO favourites (user_id, post_id) VALUES (?, ?)", userID, postID)
	return true, err
}

func RemoveFavourite(userID, postID int64) error {
	_, err := DB.Exec("DELETE FROM favourites WHERE user_id = ? AND post_id = ?", userID, postID)
	return err
}

func ListFavourites(userID int64) ([]Post, error) {
	rows, err := DB.Query(`
		SELECT p.id, p.title, p.description, p.media_type, p.filename, p.thumbnail,
		       p.locked, p.processing, p.created_at, p.recipe_json, p.status, p.scheduled_at
		FROM posts p JOIN favourites f ON p.id = f.post_id
		WHERE f.user_id = ? AND p.`+publicPostWhere+`
		ORDER BY f.created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var posts []Post
	for rows.Next() {
		p, err := scanPost(rows)
		if err != nil {
			return nil, err
		}
		posts = append(posts, *p)
	}
	return posts, nil
}

// ── Tips ──

func GetTipCount(postID int64) (int, error) {
	var count int
	err := DB.QueryRow("SELECT COUNT(*) FROM tips WHERE post_id = ?", postID).Scan(&count)
	return count, err
}

func HasUserTipped(userID, postID int64) (bool, error) {
	var count int
	err := DB.QueryRow("SELECT COUNT(*) FROM tips WHERE user_id = ? AND post_id = ?", userID, postID).Scan(&count)
	return count > 0, err
}

func CreateTip(userID, postID int64, amountCents int) error {
	_, err := DB.Exec("INSERT INTO tips (user_id, post_id, amount_cents) VALUES (?, ?, ?)", userID, postID, amountCents)
	return err
}

func GetTotalTipAmount(postID int64) (int, error) {
	var total int
	err := DB.QueryRow("SELECT COALESCE(SUM(amount_cents), 0) FROM tips WHERE post_id = ?", postID).Scan(&total)
	return total, err
}

// ── Purchases (per-item mock payments) ──

// CreatePurchase records a per-item unlock. Duplicate purchases are ignored.
func CreatePurchase(userID, postID int64, priceCents int) error {
	_, err := DB.Exec(
		"INSERT OR IGNORE INTO purchases (user_id, post_id, price_cents) VALUES (?, ?, ?)",
		userID, postID, priceCents,
	)
	return err
}

func HasUserPurchased(userID, postID int64) (bool, error) {
	var count int
	err := DB.QueryRow("SELECT COUNT(*) FROM purchases WHERE user_id = ? AND post_id = ?", userID, postID).Scan(&count)
	return count > 0, err
}

// ── Linked Posts ──

func SetPostLinks(postID int64, linkedIDs []int64) error {
	// Remove existing links for this post
	if _, err := DB.Exec("DELETE FROM post_links WHERE post_id = ?", postID); err != nil {
		return err
	}

	for i, linkedID := range linkedIDs {
		_, err := DB.Exec(
			"INSERT INTO post_links (post_id, linked_post_id, order_index) VALUES (?, ?, ?)",
			postID, linkedID, i,
		)
		if err != nil {
			return err
		}
	}
	return nil
}

func GetPostLinks(postID int64) ([]PostLink, error) {
	rows, err := DB.Query(`
		SELECT pl.id, pl.post_id, pl.linked_post_id, p.title, pl.order_index
		FROM post_links pl JOIN posts p ON pl.linked_post_id = p.id
		WHERE pl.post_id = ? ORDER BY pl.order_index ASC`, postID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var links []PostLink
	for rows.Next() {
		var l PostLink
		if err := rows.Scan(&l.ID, &l.PostID, &l.LinkedPostID, &l.LinkedTitle, &l.OrderIndex); err != nil {
			return nil, err
		}
		links = append(links, l)
	}
	return links, nil
}

// ── Helpers ──

func generateToken(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// parseTime tries multiple formats to parse timestamps from SQLite.
func parseTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	// Go's time.Time.String() appends a monotonic clock suffix (" m=+...").
	if i := strings.Index(s, " m="); i > 0 {
		s = s[:i]
	}
	formats := []string{
		time.RFC3339,
		time.RFC3339Nano,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05Z",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05.999999999 -0700 MST",
		"2006-01-02 15:04:05 -0700 MST",
		"2006-01-02 15:04:05.999999999 -0700",
		"2006-01-02 15:04:05.999999999",
	}
	for _, f := range formats {
		if t, err := time.Parse(f, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("cannot parse time: %q", s)
}

// hashPassword creates a bcrypt hash. New and rehashed credentials always use
// bcrypt; CheckPassword still understands the legacy SHA-256 salt:hash format.
func hashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

// CheckPassword verifies a bcrypt hash, or a legacy single-round
// sha256(salt+password) hash stored as 32-hex salt ":" 64-hex digest.
func CheckPassword(password, stored string) bool {
	if strings.HasPrefix(stored, "$2a$") || strings.HasPrefix(stored, "$2b$") || strings.HasPrefix(stored, "$2y$") {
		return bcrypt.CompareHashAndPassword([]byte(stored), []byte(password)) == nil
	}
	if len(stored) != 97 || stored[32] != ':' {
		return false
	}
	salt := stored[:32]
	expected := stored[33:]
	sum := sha256Hash(salt + password)
	return subtle.ConstantTimeCompare([]byte(sum), []byte(expected)) == 1
}

// NeedsPasswordRehash reports whether a stored hash is legacy or below the
// current bcrypt cost. Callers rehash transparently after a successful login.
func NeedsPasswordRehash(stored string) bool {
	if !strings.HasPrefix(stored, "$2a$") && !strings.HasPrefix(stored, "$2b$") && !strings.HasPrefix(stored, "$2y$") {
		return true
	}
	cost, err := bcrypt.Cost([]byte(stored))
	return err != nil || cost < bcrypt.DefaultCost
}

func sha256Hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}
