package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/longkeyy/sqlx-mcp-server/internal/config"
	_ "modernc.org/sqlite"
)

// The startup errors below are what an operator sees in the logs, so they must
// name the database and the problem without echoing the DSN.

func TestNewAppServerRedactsInvalidDSN(t *testing.T) {
	const password = "s3cr3t"
	_, err := newAppServer(testDatabaseConfig("app", "app", "mysql://alice:"+password+"%zz@db.internal/app"))
	if err == nil {
		t.Fatal("expected a parse error")
	}

	message := err.Error()
	if !strings.Contains(message, `database "app"`) || !strings.Contains(message, "invalid DSN") {
		t.Fatalf("expected an error naming the database, got %q", message)
	}
	for _, fragment := range []string{password, "alice", "db.internal"} {
		if strings.Contains(message, fragment) {
			t.Fatalf("startup error leaks %q: %q", fragment, message)
		}
	}
}

func TestNewAppServerRedactsConnectionErrors(t *testing.T) {
	const password = "s3cr3t"
	// Port 1 on loopback refuses immediately, so this stays fast and offline.
	_, err := newAppServer(testDatabaseConfig("app", "app", "postgres://alice:"+password+"@127.0.0.1:1/app?sslmode=disable"))
	if err == nil {
		t.Fatal("expected a connection error")
	}

	message := err.Error()
	if !strings.Contains(message, `database "app" connection failed`) {
		t.Fatalf("expected a connection failure for the database, got %q", message)
	}
	for _, fragment := range []string{password, "alice"} {
		if strings.Contains(message, fragment) {
			t.Fatalf("startup error leaks %q: %q", fragment, message)
		}
	}
}

// The drivers rarely echo credentials, and never offline, so this stands in a
// driver whose error repeats both the connection string and the raw DSN.
func TestNewAppServerRedactsDriverErrorsThatEchoTheDSN(t *testing.T) {
	password, querySecret := rand.Text(), rand.Text()
	// %2F makes the decoded password, which the MySQL connection string
	// carries, differ from the form written in the DSN.
	raw := "mysql://alice:" + password + "%2F@db.internal/app?token=" + querySecret
	sqlOpen = func(driverName, connStr string) (*sql.DB, error) {
		return nil, fmt.Errorf("%s: cannot open %s (configured as %q)", driverName, connStr, raw)
	}
	t.Cleanup(func() { sqlOpen = sql.Open })

	_, err := newAppServer(testDatabaseConfig("app", "app", raw))
	if err == nil {
		t.Fatal("expected a connection error")
	}
	message := err.Error()
	if !strings.Contains(message, `database "app" connection failed`) || !strings.Contains(message, "db.internal") {
		t.Fatalf("expected the driver error with its non-secret context, got %q", message)
	}
	for _, secret := range []string{password, querySecret} {
		if strings.Contains(message, secret) {
			t.Fatalf("startup error leaks a credential: %q", message)
		}
	}
}

func TestBuildAppServersOpensAndClosesEveryDatabase(t *testing.T) {
	apps, err := BuildAppServers([]config.DatabaseConfig{
		testDatabaseConfig("first", "First DB", sqliteFileDSN(t, "first")),
		testDatabaseConfig("second", "Second DB", sqliteFileDSN(t, "second")),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Closing is idempotent, so this only matters if the test fails early.
	t.Cleanup(func() { CloseAppServers(apps) })

	if len(apps) != 2 || apps["first"] == nil || apps["second"] == nil {
		t.Fatalf("expected apps keyed by ID, got %v", apps)
	}
	second, err := GetDefaultApp(apps, "second")
	if err != nil {
		t.Fatal(err)
	}
	if second != apps["second"] || second.MCPServer() == nil {
		t.Fatalf("expected the second app with an MCP server, got %+v", second)
	}
	if _, err := GetDefaultApp(apps, "missing"); err == nil || !strings.Contains(err.Error(), `default database "missing" was not initialized`) {
		t.Fatalf("expected a missing default database error, got %v", err)
	}

	CloseAppServers(apps)
	for id, app := range apps {
		if err := app.db.PingContext(context.Background()); err == nil || !strings.Contains(err.Error(), "database is closed") {
			t.Fatalf("expected the %s pool to be closed, got %v", id, err)
		}
	}
}

func TestBuildAppServersReturnsNothingWhenOneDatabaseFails(t *testing.T) {
	apps, err := BuildAppServers([]config.DatabaseConfig{
		testDatabaseConfig("good", "Good DB", sqliteFileDSN(t, "good")),
		testDatabaseConfig("bad", "Bad DB", "mysql://alice:s3cr3t%zz@db.internal/app"),
	})
	if err == nil {
		CloseAppServers(apps)
		t.Fatal("expected the bad database to fail")
	}
	if apps != nil {
		t.Fatalf("expected no apps after a failure, got %v", apps)
	}
	if !strings.Contains(err.Error(), `database "bad"`) {
		t.Fatalf("expected the error to name the bad database, got %q", err)
	}
}
