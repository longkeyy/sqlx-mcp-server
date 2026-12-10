package config

import (
	"crypto/rand"
	"strings"
	"testing"

	"github.com/longkeyy/sqlx-mcp-server/internal/adminauth"
)

func TestParseConfigUsesDBURLAsDSN(t *testing.T) {
	config, err := parseConfig(nil, map[string]string{
		envDatabaseURL: "sqlite:///tmp/example.db",
		envListen:      ":8090",
	})
	if err != nil {
		t.Fatal(err)
	}

	if config.DSN != "sqlite:///tmp/example.db" {
		t.Fatalf("expected DSN from DB_URL, got %q", config.DSN)
	}
	if config.Listen != ":8090" {
		t.Fatalf("expected listen address from LISTEN, got %q", config.Listen)
	}
	if config.DefaultDatabase != defaultDatabaseID {
		t.Fatalf("expected default database id, got %q", config.DefaultDatabase)
	}
	if len(config.Databases) != 1 || config.Databases[0].ID != defaultDatabaseID {
		t.Fatalf("unexpected databases: %+v", config.Databases)
	}
}

func TestParseConfigUsesDBNameAsDefaultInstanceName(t *testing.T) {
	config, err := parseConfig(nil, map[string]string{
		envDatabaseURL:  "sqlite://:memory:",
		envDatabaseName: "app-db",
	})
	if err != nil {
		t.Fatal(err)
	}

	if config.Name != "app-db" {
		t.Fatalf("expected instance name from DB_NAME, got %q", config.Name)
	}
	if config.DSN != "sqlite://:memory:" {
		t.Fatalf("expected DSN to remain independent from instance name, got %q", config.DSN)
	}
	if config.Databases[0].Name != "app-db" {
		t.Fatalf("expected database display name from DB_NAME, got %q", config.Databases[0].Name)
	}
}

func TestParseConfigLoadsDefaultDatabaseMemo(t *testing.T) {
	config, err := parseConfig(nil, map[string]string{
		envDatabaseURL:  "sqlite://:memory:",
		envDatabaseMemo: "temporary sqlite database for smoke tests",
	})
	if err != nil {
		t.Fatal(err)
	}

	if config.Databases[0].Memo != "temporary sqlite database for smoke tests" {
		t.Fatalf("expected default database memo, got %q", config.Databases[0].Memo)
	}
}

func TestParseConfigUsesCLIListen(t *testing.T) {
	config, err := parseConfig(nil, map[string]string{
		envDatabaseURL: "sqlite://:memory:",
		envListen:      ":8088",
	})
	if err != nil {
		t.Fatal(err)
	}
	if config.Listen != ":8088" {
		t.Fatalf("expected listen address from env, got %q", config.Listen)
	}

	config, err = parseConfig([]string{"--listen", "127.0.0.1:18088"}, map[string]string{
		envDatabaseURL: "sqlite://:memory:",
		envListen:      ":8088",
	})
	if err != nil {
		t.Fatal(err)
	}
	if config.Listen != "127.0.0.1:18088" {
		t.Fatalf("expected CLI listen address to win, got %q", config.Listen)
	}
}

func TestParseConfigUsesAuthToken(t *testing.T) {
	config, err := parseConfig(nil, map[string]string{
		envDatabaseURL: "sqlite://:memory:",
		envAuthToken:   "env-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if config.AuthToken != "env-token" {
		t.Fatalf("expected auth token from env, got %q", config.AuthToken)
	}

	config, err = parseConfig([]string{"--auth-token", "cli-token"}, map[string]string{
		envDatabaseURL: "sqlite://:memory:",
		envAuthToken:   "env-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if config.AuthToken != "cli-token" {
		t.Fatalf("expected CLI auth token to win, got %q", config.AuthToken)
	}
}

func TestParseConfigUsesAdminToken(t *testing.T) {
	envToken, cliToken := rand.Text(), rand.Text()
	config, err := ParseArgs([]string{"serve"}, map[string]string{envAdminToken: " " + envToken + " "})
	if err != nil {
		t.Fatal(err)
	}
	if config.AdminToken != envToken {
		t.Fatalf("expected the trimmed admin token from env, got %q", config.AdminToken)
	}

	config, err = ParseArgs([]string{"serve", "--admin-token", cliToken}, map[string]string{envAdminToken: envToken})
	if err != nil {
		t.Fatal(err)
	}
	if config.AdminToken != cliToken {
		t.Fatalf("expected the CLI admin token to win, got %q", config.AdminToken)
	}

	config, err = ParseArgs([]string{"serve"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if config.AdminToken != "" {
		t.Fatalf("expected no admin token by default, got %q", config.AdminToken)
	}
}

func TestParseConfigRejectsABadAdminTokenForServe(t *testing.T) {
	short := strings.Repeat("x", adminauth.MinTokenLength-1)
	long := strings.Repeat("x", adminauth.MinTokenLength)
	for name, token := range map[string]string{
		"too short":    short,
		"inner space":  long + " " + long,
		"non-ASCII":    long + "\u00e9",
		"control 0x7f": long + "\x7f",
	} {
		for _, args := range [][]string{
			{"serve", "--admin-token", token},
			{"--listen", "127.0.0.1:0", "--dsn", "sqlite://:memory:", "--admin-token", token},
		} {
			_, err := ParseArgs(args, nil)
			if err == nil {
				t.Fatalf("%s: %v: accepted the admin token", name, args)
			}
			if !strings.Contains(err.Error(), "ADMIN_TOKEN") || strings.Contains(err.Error(), long) || strings.Contains(err.Error(), short) {
				t.Fatalf("%s: %v: the error should name the setting but not echo the token: %v", name, args, err)
			}
		}
		if _, err := ParseArgs([]string{"serve"}, map[string]string{envAdminToken: token}); err == nil {
			t.Fatalf("%s: accepted ADMIN_TOKEN", name)
		}
	}

	// stdio never serves the management API, so a shared .env with a short
	// token must not stop it.
	if _, err := ParseArgs([]string{"stdio", "--dsn", "sqlite://:memory:", "--admin-token", short}, nil); err != nil {
		t.Fatalf("stdio rejected an admin token it does not use: %v", err)
	}
}

// One value for both settings would let every MCP client manage the server.
func TestParseConfigRefusesAnAdminTokenThatIsAlsoTheMCPToken(t *testing.T) {
	shared := "shared-" + rand.Text()
	for _, tc := range []struct {
		args []string
		env  map[string]string
	}{
		{[]string{"serve", "--auth-token", shared, "--admin-token", shared}, nil},
		{[]string{"serve"}, map[string]string{envAuthToken: shared, envAdminToken: " " + shared + " "}},
		{[]string{"serve", "--admin-token", shared}, map[string]string{envAuthToken: shared}},
	} {
		_, err := ParseArgs(tc.args, tc.env)
		if err == nil {
			t.Fatalf("%v %v: accepted the MCP token as the admin token", tc.args, tc.env)
		}
		message := err.Error()
		if !strings.Contains(message, "ADMIN_TOKEN") || !strings.Contains(message, "AUTH_TOKEN") || strings.Contains(message, shared) {
			t.Fatalf("the error should name both settings but not echo the token: %v", err)
		}
	}
	if _, err := ParseArgs([]string{"serve", "--auth-token", rand.Text(), "--admin-token", rand.Text()}, nil); err != nil {
		t.Fatalf("different tokens were refused: %v", err)
	}
}

func TestParseConfigLoadsNamedDatabases(t *testing.T) {
	config, err := parseConfig(nil, map[string]string{
		"DB_APP_URL":            "sqlite:///tmp/app.db",
		"DB_APP_NAME":           "app-db",
		"DB_APP_MEMO":           "primary application database",
		"DB_APP_MAX_OPEN_CONNS": "8",
		"DB_APP_MAX_IDLE_CONNS": "2",
		"DB_REPORTING_URL":      "sqlite:///tmp/reporting.db",
		envDatabaseMaxOpenConns: "3",
		envDefaultDatabase:      "APP",
	})
	if err != nil {
		t.Fatal(err)
	}

	if config.DefaultDatabase != "app" {
		t.Fatalf("expected app default database, got %q", config.DefaultDatabase)
	}
	if len(config.Databases) != 2 {
		t.Fatalf("expected two databases, got %+v", config.Databases)
	}
	if config.Databases[0].ID != "app" || config.Databases[1].ID != "reporting" {
		t.Fatalf("expected sorted database ids, got %+v", config.Databases)
	}
	if config.Databases[0].Name != "app-db" {
		t.Fatalf("expected optional database name, got %+v", config.Databases[0])
	}
	if config.Databases[0].Memo != "primary application database" {
		t.Fatalf("expected optional database memo, got %+v", config.Databases[0])
	}
	if config.Databases[1].MaxOpenConns != 3 || config.Databases[1].MaxIdleConns != defaultMaxIdleConns {
		t.Fatalf("expected reporting to use global pool defaults, got %+v", config.Databases[1])
	}
	if config.Databases[0].MaxOpenConns != 8 || config.Databases[0].MaxIdleConns != 2 {
		t.Fatalf("expected app to use per-database pool settings, got %+v", config.Databases[0])
	}
}

func TestParseConfigRejectsInvalidDatabaseID(t *testing.T) {
	_, err := parseConfig(nil, map[string]string{
		"DB_BAD.ID_URL": "sqlite://:memory:",
	})
	if err == nil {
		t.Fatal("expected invalid database id error")
	}
}

func TestParseConfigRejectsUnknownDefaultDatabase(t *testing.T) {
	_, err := parseConfig(nil, map[string]string{
		"DB_APP_URL":       "sqlite:///tmp/app.db",
		envDefaultDatabase: "missing",
	})
	if err == nil {
		t.Fatal("expected unknown default database error")
	}
}

func TestParseConfigRejectsInvalidPoolSettings(t *testing.T) {
	_, err := parseConfig(nil, map[string]string{
		"DB_APP_URL":            "sqlite:///tmp/app.db",
		"DB_APP_MAX_OPEN_CONNS": "1",
		"DB_APP_MAX_IDLE_CONNS": "2",
	})
	if err == nil {
		t.Fatal("expected invalid pool settings error")
	}
}

func TestParseConfigRejectsDuplicateNormalizedDatabaseID(t *testing.T) {
	_, err := parseConfig(nil, map[string]string{
		"DB_APP_URL": "sqlite:///tmp/app.db",
		"DB_app_URL": "sqlite:///tmp/app2.db",
	})
	if err == nil {
		t.Fatal("expected duplicate database id error")
	}
}
