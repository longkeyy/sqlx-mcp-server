package dsn

import (
	"errors"
	"net/url"
	"strings"
)

// ErrUnshowable reports a DSN that Redact and KeepSecrets refuse to take apart:
// one without a scheme, with a fragment, or with ";" in its query. Not every
// driver splits those the same way, so neither function guesses.
var ErrUnshowable = errors.New("dsn: cannot take this DSN apart safely")

// ErrInvalidPassword means an edit supplied conflicting or malformed login credentials.
var ErrInvalidPassword = errors.New("supply one URL-encoded password in the URL or its query")

// passwordKeys are aliases accepted by the edit API for one login password.
// Not all drivers accept these aliases directly.
var passwordKeys = map[string]bool{"password": true, "passwd": true, "pass": true, "pwd": true}

// parts is a URL-style DSN cut the way net/url cuts it, each piece kept exactly
// as written: the query starts at the first "?", the authority ends at the
// first "/" after the scheme, the userinfo ends at the last "@" of the
// authority and its password starts after the first ":".
type parts struct {
	scheme   string   // up to and including "://"
	userinfo string   // before the last "@" of the authority
	hasUser  bool     // the authority has an "@"
	rest     string   // host, port and path
	query    []string // the pairs between "&"; nil when the query is empty
}

// Redact returns a DSN without its credentials, for showing it to someone who
// may change it but must not read its secrets: the userinfo password goes, and
// so do the credential query parameters that have a value (see
// sensitiveQueryParams; empty ones are no secret and stay). Everything else
// stays exactly as written. hadSecret tells whether anything was removed.
// SQLite DSNs hold no credentials and come back unchanged.
func Redact(raw string) (shown string, hadSecret bool, err error) {
	if strings.HasPrefix(raw, "sqlite://") {
		return raw, false, nil
	}
	p, err := split(raw)
	if err != nil {
		return "", false, err
	}
	if p.password() != "" {
		hadSecret = true
		p.userinfo = p.user()
		p.hasUser = p.userinfo != ""
	}
	kept := make([]string, 0, len(p.query))
	for _, pair := range p.query {
		if credential(pair) != "" && value(pair) != "" {
			hadSecret = true
			continue
		}
		kept = append(kept, pair)
	}
	p.query = kept
	return p.String(), hadSecret, nil
}

// KeepSecrets completes next, a DSN edited from what Redact showed of stored,
// with the credentials of stored that next leaves out. What next gives itself
// always wins. The userinfo password and its query aliases (passwordKeys) are
// one credential: when next gives none of them, stored's userinfo password and
// aliases are carried over. Every other credential parameter is carried over
// when next gives it no value. Empty entries next has for a carried credential
// are dropped, so that they cannot shadow it. Carried query parameters are
// added at the end, in stored's order, and only between DSNs for the same
// driver (Config.SQLDriver): the parameters of one would mean something else
// to another. The userinfo password goes to any address and driver, because a
// blank password always keeps the saved one. Nothing is carried to or from
// SQLite.
func KeepSecrets(stored, next string) (string, error) {
	if strings.HasPrefix(next, "sqlite://") {
		return next, nil
	}
	n, err := split(next)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(stored, "sqlite://") {
		return next, nil
	}
	s, err := split(stored)
	if err != nil {
		return "", err
	}

	driver := sqlDriver(next)
	given, err := n.editedCredentials(driver)
	if err != nil {
		return "", err
	}
	if !given["password"] && s.password() != "" {
		n.userinfo, n.hasUser = n.user()+":"+s.password(), true
	}
	carried := map[string]bool{}
	if driver != "" && driver == sqlDriver(stored) {
		for _, pair := range s.query {
			if name := credential(pair); name != "" && !given[name] && value(pair) != "" {
				carried[name] = true
			}
		}
	}

	// Drop blank placeholders in the edit, not in the saved value: a driver
	// may use the first of several stored parameters even when it is empty.
	given["password"] = given["password"] || n.password() != ""
	query := n.query[:0]
	for _, pair := range n.query {
		name := credential(pair)
		if value(pair) == "" && (carried[name] || given[name]) {
			continue
		}
		query = append(query, pair)
	}
	for _, pair := range s.query {
		if carried[credential(pair)] {
			query = append(query, pair)
		}
	}
	n.query = query
	// SQL Server treats even the empty colon in user:@host as a password
	// and rejects a second one supplied in the query.
	if driver == string(DriverMSSQL) && n.password() == "" {
		n.userinfo = n.user()
	}
	return n.String(), nil
}

// editedCredentials puts a newly supplied password where the destination
// driver reads it. Stored parameters are never reinterpreted as new input.
func (p *parts) editedCredentials(driver string) (map[string]bool, error) {
	given := map[string]bool{"password": p.password() != ""}
	query := p.query[:0]
	for _, pair := range p.query {
		name := credential(pair)
		if name == "" || value(pair) == "" {
			query = append(query, pair)
			continue
		}
		if name == "password" {
			key, raw, _ := strings.Cut(pair, "=")
			password, err := url.QueryUnescape(raw)
			if err != nil || given[name] {
				return nil, ErrInvalidPassword
			}
			if driver == string(DriverMySQL) {
				// MySQL reads passwords only from userinfo. Escape just the
				// password; the username is already encoded.
				p.userinfo, p.hasUser = p.user()+url.UserPassword("", password).String(), true
				given[name] = true
				continue
			}
			if decoded, _ := url.QueryUnescape(key); decoded != "password" {
				pair = "password=" + raw
			}
		}
		given[name] = true
		query = append(query, pair)
	}
	p.query = query
	return given, nil
}

func split(raw string) (parts, error) {
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok || !validScheme(scheme) || strings.Contains(raw, "#") {
		return parts{}, ErrUnshowable
	}
	rest, query, _ := strings.Cut(rest, "?")
	if strings.Contains(query, ";") {
		return parts{}, ErrUnshowable
	}
	p := parts{scheme: scheme + "://", rest: rest}
	authority := rest
	if slash := strings.Index(rest, "/"); slash >= 0 {
		authority = rest[:slash]
	}
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		p.userinfo, p.hasUser, p.rest = rest[:at], true, rest[at+1:]
	}
	if query != "" {
		p.query = strings.Split(query, "&")
	}
	return p, nil
}

// String puts the parts back together. An empty query leaves no "?".
func (p parts) String() string {
	var b strings.Builder
	b.WriteString(p.scheme)
	if p.hasUser {
		b.WriteString(p.userinfo)
		b.WriteByte('@')
	}
	b.WriteString(p.rest)
	if query := strings.Join(p.query, "&"); query != "" {
		b.WriteByte('?')
		b.WriteString(query)
	}
	return b.String()
}

// user returns the user name as written, or "".
func (p parts) user() string {
	user, _, _ := strings.Cut(p.userinfo, ":")
	return user
}

// password returns the userinfo password as written, or "".
func (p parts) password() string {
	_, password, _ := strings.Cut(p.userinfo, ":")
	return password
}

// credential names the credential a query pair carries, or "" for none: the
// password aliases are all "password", like the userinfo password, and every
// other credential parameter is its own.
func credential(pair string) string {
	key, _, _ := strings.Cut(pair, "=")
	name := sensitiveKey(key)
	if passwordKeys[name] {
		return "password"
	}
	return name
}

// value returns what a query pair sets: "" for "key=" and for "key".
func value(pair string) string {
	_, v, _ := strings.Cut(pair, "=")
	return v
}

// sqlDriver returns the database/sql driver a DSN opens, or "" when it does not
// parse.
func sqlDriver(raw string) string {
	cfg, err := Parse(raw)
	if err != nil {
		return ""
	}
	return cfg.SQLDriver
}

func validScheme(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z':
		case i > 0 && ('0' <= r && r <= '9' || r == '+' || r == '-' || r == '.'):
		default:
			return false
		}
	}
	return true
}
