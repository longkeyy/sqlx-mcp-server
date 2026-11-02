package dsn

import (
	"fmt"
	"net/url"
	"strings"
)

// SQLite URLs encode a filename after sqlite://, not a network authority.
// Keep relative paths relative and pass URI options through to SQLite itself.
func parseSQLite(raw string) (*Config, error) {
	body := strings.TrimPrefix(raw, "sqlite://")
	if strings.Contains(body, "#") {
		return nil, fmt.Errorf("invalid SQLite DSN: escape filename fragments")
	}
	escaped, query, hasQuery := strings.Cut(body, "?")
	path, err := url.PathUnescape(escaped)
	if err != nil || path == "" || strings.ContainsRune(path, 0) {
		return nil, fmt.Errorf("invalid SQLite database path")
	}
	if _, err := url.ParseQuery(query); err != nil {
		return nil, fmt.Errorf("invalid SQLite query parameters")
	}
	conn := "file:" + (&url.URL{Path: path}).EscapedPath()
	if path == ":memory:" {
		conn = ":memory:"
		if hasQuery {
			conn = "file::memory:"
		}
	}
	if hasQuery {
		conn += "?" + query
	}
	return &Config{Driver: DriverSQLite, SQLDriver: string(DriverSQLite), RawDSN: raw, ConnStr: conn, Database: path}, nil
}
