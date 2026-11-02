package instances

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"testing"
)

func TestSQLiteProbeEscapedPathAndMemory(t *testing.T) {
	t.Chdir(t.TempDir())
	path := "probe ?#%.db"
	raw := "sqlite://" + (&url.URL{Path: path}).EscapedPath()
	// Create the exact filename with a URI; the probe must not stat its escaped form.
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath())
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Ping(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for _, value := range []string{raw, "sqlite://:memory:", "sqlite://:memory:?cache=shared", "sqlite://named-memory?mode=memory&cache=shared"} {
		if _, err := validateDSN(value); err != nil {
			t.Fatalf("validate %s: %v", value, err)
		}
		if err := probeConn(context.Background(), value); err != nil {
			t.Fatalf("probe %s: %v", value, err)
		}
	}
	if err := probeConn(context.Background(), "sqlite://missing.db"); err == nil {
		t.Fatal("missing database accepted")
	}
	if _, err := os.Stat("missing.db"); !os.IsNotExist(err) {
		t.Fatal("probe created missing file")
	}
	if _, err := os.Stat("named-memory"); !os.IsNotExist(err) {
		t.Fatal("memory probe created file")
	}
}
