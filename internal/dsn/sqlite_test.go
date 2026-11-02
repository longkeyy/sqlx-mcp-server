package dsn

import (
	"database/sql"
	_ "modernc.org/sqlite"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestSQLitePathsAndOptions(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, path := range []string{"relative.db", "./dot.db", "sub/nested.db", filepath.Join(t.TempDir(), "absolute.db"), "space ?#%.db"} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		raw := "sqlite://" + (&url.URL{Path: path}).EscapedPath()
		cfg, err := Parse(raw + "?_pragma=foreign_keys(1)")
		if err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open(cfg.SQLDriver, cfg.ConnStr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec("CREATE TABLE example(id integer)"); err != nil {
			t.Fatal(err)
		}
		var enabled int
		if err = db.QueryRow("PRAGMA foreign_keys").Scan(&enabled); err != nil || enabled != 1 {
			t.Fatalf("pragma=%d err=%v", enabled, err)
		}
		db.Close()
		if _, err = os.Stat(path); err != nil {
			t.Fatalf("wrong path %s: %v", path, err)
		}
		ro, err := Parse(raw + "?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		db, err = sql.Open(ro.SQLDriver, ro.ConnStr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec("INSERT INTO example VALUES(1)"); err == nil {
			t.Fatal("mode=ro allowed write")
		}
		db.Close()
	}
}
func TestSQLiteMemoryDoesNotCreateFile(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, raw := range []string{"sqlite://:memory:", "sqlite://:memory:?cache=shared&_pragma=foreign_keys(1)"} {
		cfg, err := Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open(cfg.SQLDriver, cfg.ConnStr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec("CREATE TABLE example(id integer)"); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
	files, err := os.ReadDir(".")
	if err != nil || len(files) != 0 {
		t.Fatalf("memory created files: %v %v", files, err)
	}
}
func TestSQLiteInvalidPaths(t *testing.T) {
	for _, raw := range []string{"sqlite://", "sqlite://%ZZ", "sqlite://a%00b", "sqlite://a#b", "sqlite://a?bad=%ZZ"} {
		if _, err := Parse(raw); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}
