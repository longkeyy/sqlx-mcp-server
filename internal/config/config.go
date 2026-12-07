package config

import (
	"fmt"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/longkeyy/sqlx-mcp-server/internal/dsn"
)

const (
	defaultDatabaseID = "default"

	defaultMaxOpenConns = 25
	defaultMaxIdleConns = 1

	envDatabaseURL          = "DB_URL"
	envDatabaseName         = "DB_NAME"
	envDatabaseMemo         = "DB_MEMO"
	envDefaultDatabase      = "DEFAULT_DB"
	envListen               = "LISTEN"
	envAuthToken            = "AUTH_TOKEN"
	envDatabaseMaxOpenConns = "DB_MAX_OPEN_CONNS"
	envDatabaseMaxIdleConns = "DB_MAX_IDLE_CONNS"
)

// AppConfig holds the application configuration
type AppConfig struct {
	Instance  string
	DSN       string
	Name      string
	Listen    string // HTTP bind address; always empty in stdio mode
	AuthToken string
	// DataDir is the cleaned --data-dir/DATA_DIR value. Parsing never touches
	// the filesystem; call PrepareDataDir before using it.
	DataDir string
	// Mode is ModeStdio or ModeServe.
	Mode string
	// LegacyHTTP marks the deprecated no-subcommand HTTP startup.
	LegacyHTTP bool
	// ExplicitStdio is true when the stdio subcommand was given.
	ExplicitStdio bool
	// Notices are operator-facing startup messages (e.g. deprecations).
	Notices         []string
	Databases       []DatabaseConfig
	DefaultDatabase string
	Warnings        []string
}

type DatabaseConfig struct {
	ID           string
	Name         string
	Memo         string
	DSN          string
	MaxOpenConns int
	MaxIdleConns int
}

// Parse reads configuration from command-line flags and environment variables.
// Priority: CLI flags > Environment variables > .env file
func Parse() (*AppConfig, error) {
	return ParseArgs(os.Args[1:], EnvMapFromOS())
}

func EnvMapFromOS() map[string]string { return envMapFromOS() }

// globalDatabaseSettings hold the settings that describe the default database
// when DB_URL is not set. nameKey records which flag or variable supplied the
// name so a warning can point at the key the operator actually set.
type globalDatabaseSettings struct {
	dsn        string
	name       string
	nameKey    string
	memo       string
	rawDefault string // already-resolved DEFAULT_DB / DEFAULT_DATABASE value
}

// parseDatabaseConfigs builds the database list from the default DSN plus every
// DB_{ID}_URL / DATABASE_{ID}_URL key. resolver collects any warnings.
func parseDatabaseConfigs(resolver *configResolver, global globalDatabaseSettings, allowEmpty bool) ([]DatabaseConfig, string, error) {
	databasesByID := map[string]DatabaseConfig{}
	// Which named databases set a display setting of their own; the global
	// name and memo only fill the gap.
	perIDName := map[string]bool{}
	perIDMemo := map[string]bool{}
	var ids []string
	globalPool, err := resolver.parsePoolConfig("", "")
	if err != nil {
		return nil, "", err
	}

	if global.dsn != "" {
		name := global.name
		if name == "" {
			name = "sql-mcp-default"
		}
		pool, err := resolver.parsePoolConfig(defaultDatabaseID, "DEFAULT")
		if err != nil {
			return nil, "", err
		}
		pool = pool.inheriting(globalPool)
		if err := validatePool(defaultDatabaseID, pool); err != nil {
			return nil, "", err
		}
		databasesByID[defaultDatabaseID] = DatabaseConfig{
			ID:           defaultDatabaseID,
			Name:         name,
			Memo:         global.memo,
			DSN:          global.dsn,
			MaxOpenConns: pool.maxOpen,
			MaxIdleConns: pool.maxIdle,
		}
		ids = append(ids, defaultDatabaseID)
	}

	namedURLs, ignoredURLs, err := discoverDatabaseURLs(resolver)
	if err != nil {
		return nil, "", err
	}
	resolver.warnUnusedDatabaseSettings(namedURLs, ignoredURLs, global.dsn != "")
	namedIDs := make([]string, 0, len(namedURLs))
	for id := range namedURLs {
		namedIDs = append(namedIDs, id)
	}
	sort.Strings(namedIDs)

	for _, id := range namedIDs {
		source := namedURLs[id]
		name, err := resolver.resolveDisplaySetting(source.id, source.rawID, settingName)
		if err != nil {
			return nil, "", err
		}
		perIDName[id] = name != ""
		if name == "" {
			name = "sql-mcp-" + id
		}
		memo, err := resolver.resolveDisplaySetting(source.id, source.rawID, settingMemo)
		if err != nil {
			return nil, "", err
		}
		perIDMemo[id] = memo != ""
		pool, err := resolver.parsePoolConfig(source.id, source.rawID)
		if err != nil {
			return nil, "", err
		}
		pool = pool.inheriting(globalPool)
		if err := validatePool(id, pool); err != nil {
			return nil, "", err
		}
		ids = append(ids, id)
		databasesByID[id] = DatabaseConfig{
			ID:           id,
			Name:         name,
			Memo:         memo,
			DSN:          source.dsn,
			MaxOpenConns: pool.maxOpen,
			MaxIdleConns: pool.maxIdle,
		}
	}

	sort.Strings(ids)
	if len(ids) == 0 {
		if allowEmpty {
			if global.rawDefault != "" {
				return nil, "", fmt.Errorf("%s %q does not match any configured database", resolver.activeKey(envDefaultDatabase, legacyEnvDefaultDatabase), global.rawDefault)
			}
			return nil, "", nil
		}
		return nil, "", fmt.Errorf("DSN is required. Use --dsn, DB_URL, or DB_{ID}_URL environment variables.\n" +
			"Supported formats:\n" +
			"  mysql://user:pass@host:3306/dbname\n" +
			"  mariadb://user:pass@host:3306/dbname\n" +
			"  oceanbase://user:pass@host:3306/dbname\n" +
			"  starrocks://user:pass@host:9030/dbname\n" +
			"  tidb://user:pass@host:4000/dbname\n" +
			"  doris://user:pass@host:9030/dbname\n" +
			"  postgres://user:pass@host:5432/dbname\n" +
			"  cockroach://user:pass@host:26257/dbname\n" +
			"  opengauss://user:pass@host:5432/dbname\n" +
			"  sqlite:///path/to/db.sqlite\n" +
			"  sqlserver://user:pass@host:1433/dbname\n" +
			"  clickhouse://user:pass@host:9000/dbname")
	}

	explicitDefault := global.rawDefault != ""
	defaultID := ""
	if explicitDefault {
		defaultKey := resolver.activeKey(envDefaultDatabase, legacyEnvDefaultDatabase)
		normalized, err := normalizeDatabaseID(global.rawDefault)
		if err != nil {
			return nil, "", fmt.Errorf("invalid %s: %w", defaultKey, err)
		}
		if _, exists := databasesByID[normalized]; !exists {
			return nil, "", fmt.Errorf("%s %q does not match any configured database", defaultKey, global.rawDefault)
		}
		defaultID = normalized
	} else if _, exists := databasesByID[defaultDatabaseID]; exists {
		defaultID = defaultDatabaseID
	} else {
		if len(ids) > 1 {
			resolver.warn("%s is not set; using %q as the default database", envDefaultDatabase, ids[0])
		}
		defaultID = ids[0]
	}

	if global.dsn == "" {
		applyGlobalDisplay(resolver, databasesByID, perIDName, perIDMemo, explicitDefault, len(ids), defaultID, namedURLs[defaultID].rawID, global)
	}

	databases := make([]DatabaseConfig, 0, len(ids))
	for _, id := range ids {
		databases = append(databases, databasesByID[id])
	}
	return databases, defaultID, nil
}

// applyGlobalDisplay fills the display name and memo of a named default
// database from the global settings, which describe the default database
// whenever DB_URL is not set. A per-ID {ID}_NAME or {ID}_MEMO always wins.
// When the default was picked implicitly among several databases, nothing
// suggests the global values describe it, so they warn instead of applying.
func applyGlobalDisplay(resolver *configResolver, databasesByID map[string]DatabaseConfig, perIDName, perIDMemo map[string]bool, explicitDefault bool, databaseCount int, defaultID, defaultRawID string, global globalDatabaseSettings) {
	applies := explicitDefault || databaseCount == 1
	database := databasesByID[defaultID]

	if global.nameKey != "" && !perIDName[defaultID] {
		if applies {
			database.Name = global.name
		} else {
			resolver.warn("%s is not applied to database %q because %s is not set; set %s or DB_%s_NAME",
				global.nameKey, defaultID, envDefaultDatabase, envDefaultDatabase, defaultRawID)
		}
	}
	if global.memo != "" && !perIDMemo[defaultID] {
		if applies {
			database.Memo = global.memo
		} else {
			resolver.warn("%s is not applied to database %q because %s is not set; set %s or DB_%s_MEMO",
				envDatabaseMemo, defaultID, envDefaultDatabase, envDefaultDatabase, defaultRawID)
		}
	}

	databasesByID[defaultID] = database
}

func parsePositiveIntEnv(key, value string) (int, error) {
	parsed, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || parsed <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	return parsed, nil
}

func normalizeDatabaseID(input string) (string, error) {
	id := strings.ToLower(strings.TrimSpace(input))
	if id == "" {
		return "", fmt.Errorf("database id must not be empty")
	}
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`).MatchString(id) {
		return "", fmt.Errorf("database id %q must contain only letters, numbers, underscores, or hyphens, and must start with a letter or number", input)
	}
	return id, nil
}

func databaseByID(databases []DatabaseConfig, id string) DatabaseConfig {
	for _, database := range databases {
		if database.ID == id {
			return database
		}
	}
	return DatabaseConfig{}
}

func envMapFromOS() map[string]string {
	env := make(map[string]string)
	for _, item := range os.Environ() {
		key, value, ok := strings.Cut(item, "=")
		if ok {
			env[key] = value
		}
	}
	return env
}

// MaskDSN masks sensitive information in a DSN for logging.
//
// Deprecated: use dsn.Mask, which also masks credential query parameters.
func MaskDSN(raw string) string {
	return dsn.Mask(raw)
}

// RedactDSN removes a DSN and the credentials it contains from text, such as
// a driver or URL-parser error, before the text is logged or returned to a
// client. Raw, quoted (%q) and percent-decoded forms are all replaced.
func RedactDSN(text, dsn string) string {
	if text == "" || dsn == "" {
		return text
	}
	text = replaceAllForms(text, dsn, MaskDSN(dsn))
	for _, secret := range dsnSecrets(dsn) {
		text = replaceAllForms(text, secret, "***")
	}
	return text
}

func replaceAllForms(text, old, replacement string) string {
	text = strings.ReplaceAll(text, old, replacement)
	quoted := strconv.Quote(old)
	if inner := quoted[1 : len(quoted)-1]; inner != old {
		text = strings.ReplaceAll(text, inner, replacement)
	}
	return text
}

// dsnSecrets returns the credential values embedded in a DSN: the userinfo
// password and password-like query parameters, as written and decoded.
func dsnSecrets(dsn string) []string {
	var secrets []string
	add := func(value string) {
		if value == "" {
			return
		}
		secrets = append(secrets, value)
		if decoded, err := url.QueryUnescape(value); err == nil && decoded != value && decoded != "" {
			secrets = append(secrets, decoded)
		}
	}
	if _, rest, ok := strings.Cut(dsn, "://"); ok {
		if at := strings.LastIndex(rest, "@"); at >= 0 {
			if _, password, ok := strings.Cut(rest[:at], ":"); ok {
				add(password)
			}
		}
	}
	for _, match := range secretQueryParamPattern.FindAllStringSubmatch(dsn, -1) {
		add(match[2])
	}
	return secrets
}

// secretQueryParamPattern matches credential-bearing DSN parameters such as
// sqlserver's password=... or clickhouse's password=...; group 1 is the key
// and separator, group 2 the value.
var secretQueryParamPattern = regexp.MustCompile(`(?i)([?&;](?:password|passwd|pwd|secret|token|access_token|api_key)=)([^&;#]*)`)
