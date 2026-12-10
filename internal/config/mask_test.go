package config

import (
	"os"
	"strings"
	"testing"
)

func TestDuplicateDatabaseErrorDoesNotLeakDSN(t *testing.T) {
	_, err := parseConfig(nil, map[string]string{
		"DB_APP_URL": "postgres://app:first-secret@db1/app",
		"DB_app_URL": "postgres://app:second-secret@db2/app",
	})
	if err == nil {
		t.Fatal("expected duplicate database id error")
	}
	for _, secret := range []string{"first-secret", "second-secret"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("configuration error leaks a DSN secret: %v", err)
		}
	}
	if !strings.Contains(err.Error(), "DB_APP_URL") || !strings.Contains(err.Error(), "DB_app_URL") {
		t.Fatalf("configuration error should name both variables: %v", err)
	}
}

func TestEnvMapFromOS(t *testing.T) {
	t.Setenv("SQL_MCP_CONFIG_TEST_VALUE", "a=b")
	env := EnvMapFromOS()
	if env["SQL_MCP_CONFIG_TEST_VALUE"] != "a=b" {
		t.Fatalf("expected environment value with '=' preserved, got %q", env["SQL_MCP_CONFIG_TEST_VALUE"])
	}
}

func TestParseReadsProcessArguments(t *testing.T) {
	original := os.Args
	t.Cleanup(func() { os.Args = original })
	os.Args = []string{"sql-mcp", "help"}
	if _, err := Parse(); err != ErrHelp {
		t.Fatalf("expected Parse to read os.Args and return ErrHelp, got %v", err)
	}
}
