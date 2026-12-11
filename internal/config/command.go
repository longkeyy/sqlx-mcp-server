package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/longkeyy/sqlx-mcp-server/internal/adminauth"
)

const (
	// ModeStdio serves MCP over standard input/output.
	ModeStdio = "stdio"
	// ModeServe serves MCP over HTTP and SSE.
	ModeServe = "serve"
	// ModeAdmin runs one administrative command and exits; the command is
	// AppConfig.AdminAction.
	ModeAdmin = "admin"

	// AdminResetPassword forgets the admin password, or replaces it when the new
	// one is given on standard input (--password-stdin).
	AdminResetPassword = "reset-password"

	// DefaultServeListen keeps `sql-mcp serve` on loopback unless the caller
	// explicitly opts into a wider bind address.
	DefaultServeListen = "127.0.0.1:8088"

	envDataDir = "DATA_DIR"

	dataDirPerm = 0o700
)

// Notices are operator-facing messages that ParseArgs attaches to an
// AppConfig. The command entrypoint logs them to stderr at startup.
const (
	NoticeLegacyHTTP  = "starting HTTP without a subcommand is deprecated; use \"sql-mcp serve --listen ADDR\" instead"
	NoticeStdioListen = "ignoring --listen in stdio mode; stdio never opens a network listener"
)

// ErrHelp signals that usage should be printed and the process should exit
// successfully. It is returned for `help`, `-h` and `--help`.
var ErrHelp = errors.New("help requested")

// ParseArgs resolves the command, flags and environment into an AppConfig.
//
// Supported forms:
//
//	sql-mcp [flags]                  stdio, or legacy HTTP when --listen/LISTEN is set
//	sql-mcp stdio [flags]            stdio; ignores --listen and LISTEN
//	sql-mcp serve [flags]            UI, API and MCP over HTTP; defaults to 127.0.0.1:8088
//	sql-mcp admin reset-password [flags]  forget the admin password, or set a new one
//	sql-mcp help | -h | --help       usage
//
// Flags may appear before or after the command. Parsing performs no I/O: the
// data directory is only normalised here and created by PrepareDataDir at
// startup, so configuration can be inspected by callers and tests safely.
func ParseArgs(args []string, env map[string]string) (*AppConfig, error) {
	var values flagValues
	var instance string
	flags := flag.NewFlagSet("sql-mcp", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&instance, "instance", "", "Explicit database instance for stdio")
	flags.StringVar(&values.dsn, "dsn", "", "Database DSN (e.g., mysql://user:pass@host:3306/db)")
	flags.StringVar(&values.name, "name", "", "Instance name for MCP server display/logging (optional)")
	flags.StringVar(&values.listen, "listen", "", "HTTP listen address (e.g., :8088 or 127.0.0.1:8088)")
	flags.StringVar(&values.dataDir, "data-dir", "", "Directory for the instance and token stores")
	flags.StringVar(&values.authToken, "auth-token", "", "Legacy MCP token with execute permission")
	flags.StringVar(&values.adminToken, "admin-token", "", "Management API token")
	flags.StringVar(&values.allowedHosts, "allowed-hosts", "", "Host headers the MCP routes accept besides loopback names")
	flags.BoolVar(&values.passwordStdin, "password-stdin", false, "Read the new admin password from standard input")

	cmd, err := parseCommand(flags, args)
	if err != nil {
		return nil, err
	}
	mode, explicitStdio := cmd.mode, cmd.explicitStdio
	if mode == ModeAdmin && cmd.adminAction == "" {
		return nil, fmt.Errorf("admin needs a command (%s); run \"sql-mcp help\" for usage", AdminResetPassword)
	}
	if values.passwordStdin && mode != ModeAdmin {
		return nil, errors.New("--password-stdin applies only to \"sql-mcp admin reset-password\"; run \"sql-mcp help\" for usage")
	}

	explicitListen := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "listen" {
			explicitListen = true
		}
	})

	listenEnv := strings.TrimSpace(env[envListen])
	appConfig := &AppConfig{
		Mode:          mode,
		Instance:      strings.TrimSpace(instance),
		ExplicitStdio: explicitStdio,
		DSN:           firstNonEmpty(values.dsn, env[envDatabaseURL]),
		Name:          firstNonEmpty(values.name, env[envDatabaseName]),
		AuthToken:     strings.TrimSpace(firstNonEmpty(values.authToken, env[envAuthToken])),
		AdminToken:    strings.TrimSpace(firstNonEmpty(values.adminToken, env[envAdminToken])),
		DataDir:       cleanPath(firstNonEmpty(values.dataDir, env[envDataDir])),
	}

	if mode == ModeAdmin {
		// The command works on the password file alone. Nothing else is read, so
		// that a setting that stops serve (a bad database URL, a short
		// ADMIN_TOKEN) cannot stop the way out of a password that is forgotten.
		return &AppConfig{
			Mode:          ModeAdmin,
			AdminAction:   cmd.adminAction,
			PasswordStdin: values.passwordStdin,
			AuthToken:     appConfig.AuthToken,
			DataDir:       appConfig.DataDir,
		}, nil
	}

	if mode == "" {
		// Backwards compatibility: a listen address in the environment or on
		// the command line keeps the original no-subcommand HTTP startup.
		if (explicitListen && strings.TrimSpace(values.listen) != "") || listenEnv != "" {
			appConfig.Mode = ModeServe
			appConfig.LegacyHTTP = true
			appConfig.Notices = append(appConfig.Notices, NoticeLegacyHTTP)
		} else {
			appConfig.Mode = ModeStdio
		}
	}

	switch appConfig.Mode {
	case ModeStdio:
		// Explicit stdio must never open a listener, even if LISTEN or
		// --listen was provided for a launcher's convenience.
		appConfig.Listen = ""
		if explicitStdio && explicitListen {
			appConfig.Notices = append(appConfig.Notices, NoticeStdioListen)
		}
	case ModeServe:
		switch {
		case explicitListen && strings.TrimSpace(values.listen) != "":
			appConfig.Listen = strings.TrimSpace(values.listen)
		case listenEnv != "":
			appConfig.Listen = listenEnv
		default:
			appConfig.Listen = DefaultServeListen
		}
		// The errors name the settings only: the values are credentials.
		if appConfig.AdminToken != "" {
			if err := adminauth.CheckToken(appConfig.AdminToken); err != nil {
				return nil, fmt.Errorf("admin token (%s or --admin-token): %w", envAdminToken, err)
			}
			// Otherwise every MCP client could manage the server.
			if appConfig.AdminToken == appConfig.AuthToken {
				return nil, fmt.Errorf("admin token (%s or --admin-token) must differ from the MCP token (%s or --auth-token)", envAdminToken, envAuthToken)
			}
		}
		// Only the serve routes check a Host header; stdio opens no listener.
		appConfig.AllowedHosts, err = parseAllowedHosts(firstNonEmpty(values.allowedHosts, env[envAllowedHosts]))
		if err != nil {
			return nil, fmt.Errorf("allowed hosts (%s or --allowed-hosts): %w", envAllowedHosts, err)
		}
	}

	resolver := newConfigResolver(env)
	if strings.TrimSpace(values.dsn) == "" {
		appConfig.DSN, err = resolver.resolve(envDatabaseURL, legacyEnvDatabaseURL, trimSpace)
		if err != nil {
			return nil, err
		}
	}
	nameKey := ""
	if strings.TrimSpace(values.name) != "" {
		nameKey = "--name"
	} else {
		appConfig.Name = resolver.preferLegacy(envDatabaseName, legacyEnvInstanceName)
		switch {
		case resolver.trim(legacyEnvInstanceName) != "":
			nameKey = legacyEnvInstanceName
		case resolver.trim(envDatabaseName) != "":
			nameKey = envDatabaseName
		}
	}
	defaultID, err := resolver.resolve(envDefaultDatabase, legacyEnvDefaultDatabase, normalizeDefaultDatabase)
	if err != nil {
		return nil, err
	}
	databases, defaultDatabase, err := parseDatabaseConfigs(resolver, globalDatabaseSettings{
		dsn:        appConfig.DSN,
		name:       appConfig.Name,
		nameKey:    nameKey,
		memo:       resolver.sanitizeMemoSetting(envDatabaseMemo, resolver.trim(envDatabaseMemo)),
		rawDefault: defaultID,
	}, servesWithoutDatabases(appConfig))
	if err != nil {
		return nil, err
	}
	appConfig.Warnings = resolver.warningsText()
	appConfig.Databases = databases
	appConfig.DefaultDatabase = defaultDatabase
	if appConfig.DSN == "" && defaultDatabase != "" {
		appConfig.DSN = databaseByID(databases, defaultDatabase).DSN
	}
	if appConfig.Name == "" && defaultDatabase != "" {
		appConfig.Name = databaseByID(databases, defaultDatabase).Name
	}

	return appConfig, nil
}

// command is what the words of the command line chose.
type command struct {
	mode          string // "", or one of the Mode constants
	explicitStdio bool
	adminAction   string // the word after "admin"
}

// parseCommand consumes an optional leading command token, and for "admin" the
// command after it. The flag package stops at the first positional argument,
// so flags both before and after each word are parsed by re-running Parse on
// the remainder with the same FlagSet. An empty mode means the legacy
// no-subcommand form.
func parseCommand(flags *flag.FlagSet, args []string) (command, error) {
	var cmd command
	remaining := args
	for {
		if err := flags.Parse(remaining); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return command{}, ErrHelp
			}
			return command{}, err
		}
		if flags.NArg() == 0 {
			return cmd, nil
		}
		word := flags.Arg(0)
		switch {
		case cmd.mode == ModeAdmin && cmd.adminAction == "":
			if word != AdminResetPassword {
				return command{}, fmt.Errorf("unknown admin command %q; run \"sql-mcp help\" for usage", word)
			}
			cmd.adminAction = word
		case cmd.mode != "":
			return command{}, fmt.Errorf("unexpected argument %q; run \"sql-mcp help\" for usage", word)
		default:
			switch word {
			case "stdio":
				cmd.mode = ModeStdio
				cmd.explicitStdio = true
			case "serve":
				cmd.mode = ModeServe
			case "admin":
				cmd.mode = ModeAdmin
			case "help":
				return command{}, ErrHelp
			default:
				return command{}, fmt.Errorf("unknown command %q; run \"sql-mcp help\" for usage", word)
			}
		}
		remaining = flags.Args()[1:]
		if len(remaining) == 0 {
			return cmd, nil
		}
	}
}

// servesWithoutDatabases reports whether startup may continue with no
// statically configured database. Only the explicit serve command is expected
// to stay healthy without any instance; stdio and the legacy HTTP startup keep
// requiring a DSN.
func servesWithoutDatabases(cfg *AppConfig) bool {
	return (cfg.Mode == ModeServe && !cfg.LegacyHTTP) || cfg.DataDir != ""
}

// PrepareDataDir creates the configured data directory with owner-only
// permissions and returns its absolute path. An empty path is a no-op. Any
// existing path must be a directory. The application calls this once at
// startup; task-owned instance storage will live there once assembled.
func PrepareDataDir(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", nil
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve data dir %q: %w", path, err)
	}
	if err := os.MkdirAll(absolute, dataDirPerm); err != nil {
		return "", fmt.Errorf("prepare data dir %q: %w", absolute, err)
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return "", fmt.Errorf("inspect data dir %q: %w", absolute, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("data dir %q is not a directory", absolute)
	}
	return absolute, nil
}

func cleanPath(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	return filepath.Clean(value)
}

type flagValues struct {
	dsn          string
	name         string
	listen       string
	dataDir      string
	authToken    string
	adminToken   string
	allowedHosts string

	passwordStdin bool
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// parseConfig is the legacy entry point; it applies the same rules as
// ParseArgs without a subcommand.
func parseConfig(args []string, env map[string]string) (*AppConfig, error) {
	return ParseArgs(args, env)
}

// Usage writes the command help text.
func Usage(w io.Writer) {
	fmt.Fprintf(w, `sql-mcp - MCP server for SQL databases

Usage:
  sql-mcp [flags]           Run MCP over stdin/stdout (default)
  sql-mcp stdio [flags]     Run MCP over stdin/stdout; ignores LISTEN
  sql-mcp serve [flags]     Run the HTTP server: management UI, API and MCP
  sql-mcp admin reset-password [flags]
                            Forget the admin password, so that the next visit to the
                            management UI chooses a new one (see --password-stdin)
  sql-mcp help              Show this help

Flags:
  --dsn string            Database DSN (default: DB_URL, or DB_{ID}_URL)
  --name string           Instance display name (default: DB_NAME)
  --instance string       Instance ID to serve over stdio (default: the configured or saved default)
  --listen string         HTTP listen address for serve (default: LISTEN, then %s)
  --data-dir string       Directory for the instance and token stores and the admin password
                          (default: DATA_DIR; serve and admin use ./data)
  --auth-token string     Legacy MCP token with execute permission (default: AUTH_TOKEN)
  --admin-token string    Management API token, 16+ visible ASCII characters (default: ADMIN_TOKEN).
                          Without one, the first visit to the management UI chooses an admin password
  --allowed-hosts string  Host headers the MCP routes accept besides loopback names, comma-separated
                          host or host:port entries (default: ALLOWED_HOSTS; see "Reverse proxy" in the README)
  --password-stdin        With admin reset-password: instead of forgetting the password, set it to
                          the first line of standard input (10 to 256 characters, not AUTH_TOKEN)
Environment:
  DB_URL, DB_NAME, DB_MEMO, DEFAULT_DB
  DB_{ID}_URL, DB_{ID}_NAME, DB_{ID}_MEMO
  DB_MAX_OPEN_CONNS, DB_MAX_IDLE_CONNS
  LISTEN, DATA_DIR, AUTH_TOKEN, ADMIN_TOKEN, ALLOWED_HOSTS

Exit status:
  0  normal shutdown (also help output)
  1  runtime failure while serving
  2  invalid command line or environment configuration

Routes (serve):
  GET  /healthz         Liveness probe; always 200 while the process is up
  POST /mcp             Streamable HTTP MCP, unified gateway (tools name an instance)
  GET  /sse             Legacy SSE MCP, unified gateway
  POST /message         Legacy SSE message endpoint, unified gateway
  POST /db/{id}/mcp     Streamable HTTP MCP bound to one instance
  GET  /db/{id}/sse     Legacy SSE MCP bound to one instance
  POST /db/{id}/message Legacy SSE message endpoint bound to one instance
       /api/...         Management API used by the UI; needs the admin token or a signed-in session
       /                Management UI

Notes:
  A listen address without a subcommand keeps the legacy HTTP startup and
  logs a migration notice. Bare "sql-mcp" starts stdio and needs a database:
  a DSN, or an instance saved in the data directory.
  "sql-mcp serve" may start with no configured database; add instances in the
  UI. Unknown /db/{id} routes answer 404.
  "sql-mcp admin reset-password" changes the files in the data directory and
  nothing else; a running server notices at once and signs everyone out.
`, DefaultServeListen)
}
