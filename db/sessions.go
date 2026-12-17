package db

import (
	"os"
	"strings"
	"time"
)

// DefaultSessionTTL is the fallback lifetime for user sessions (90 days).
const DefaultSessionTTL = 90 * 24 * time.Hour

// sqlTimeLayout matches SQLite's datetime('now') text format. Storing session
// timestamps in this layout keeps comparisons and parseTime consistent.
const sqlTimeLayout = "2006-01-02 15:04:05"

// SessionTTL returns the configured session lifetime from SESSION_TTL (a Go
// duration such as "2160h" or "72h"). Unset, invalid or non-positive values
// fall back to DefaultSessionTTL.
func SessionTTL() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("SESSION_TTL")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return DefaultSessionTTL
}

func formatSQLTime(t time.Time) string {
	return t.UTC().Format(sqlTimeLayout)
}
