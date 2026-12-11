package main

import (
	"bytes"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/longkeyy/sqlx-mcp-server/internal/adminauth"
)

func TestLogAdminAccess(t *testing.T) {
	// Well formed, so that the guard takes it for a password that is set.
	const hash = "$argon2id$v=19$m=65536,t=3,p=2$c2FsdHNhbHRzYWx0$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5"
	const adminToken = "admin-token-for-the-log-test"
	tcp := func(host string) net.Addr { return &net.TCPAddr{IP: net.ParseIP(host), Port: 8088} }
	write := func(name, content string) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	both := func(steps ...func(t *testing.T, dir string)) func(t *testing.T, dir string) {
		return func(t *testing.T, dir string) {
			t.Helper()
			for _, step := range steps {
				step(t, dir)
			}
		}
	}
	passwordSet := write(passwordFile, hash+"\n")
	legacy := write(legacyTokenName, "sqladmin_0123456789abcdef0123456789abcdef\n")

	const (
		notSet        = "Admin password: not set yet; the first visitor to open the management UI chooses it"
		exposed       = "Warning: no admin password is set and the server listens on "
		tokenOnly     = "Admin password: none; the management UI signs in with ADMIN_TOKEN"
		fromTheConfig = "Admin token: from ADMIN_TOKEN or --admin-token"
	)
	for _, tc := range []struct {
		name       string
		adminToken string
		prepare    func(t *testing.T, dir string)
		addr       net.Addr
		want       []string
		wantNot    []string
	}{
		{name: "nothing set, on 127.0.0.1", addr: tcp("127.0.0.1"), want: []string{notSet}, wantNot: []string{"Warning", fromTheConfig}},
		{name: "nothing set, on ::1", addr: tcp("::1"), want: []string{notSet}, wantNot: []string{"Warning"}},
		{name: "nothing set, on every address", addr: tcp("0.0.0.0"), want: []string{notSet, exposed + "0.0.0.0:8088", "set ADMIN_TOKEN, or open the UI now"}},
		{name: "nothing set, on every IPv6 address", addr: tcp("::"), want: []string{exposed + "[::]:8088"}},
		{name: "nothing set, on a LAN address", addr: tcp("192.168.1.20"), want: []string{exposed + "192.168.1.20:8088"}},
		{name: "nothing set, on a socket that is no TCP address", addr: &net.UnixAddr{Name: "/run/sql-mcp.sock", Net: "unix"}, want: []string{exposed}},
		{name: "ADMIN_TOKEN, on every address", adminToken: adminToken, addr: tcp("0.0.0.0"),
			want: []string{fromTheConfig, tokenOnly}, wantNot: []string{"Warning", "not set yet", adminToken}},
		{name: "a password, on every address", addr: tcp("0.0.0.0"), prepare: passwordSet,
			want: []string{"Admin password: set ("}, wantNot: []string{"Warning", "not set yet", hash}},
		{name: "a password and ADMIN_TOKEN", adminToken: adminToken, addr: tcp("0.0.0.0"), prepare: passwordSet,
			want: []string{fromTheConfig, "Admin password: set ("}, wantNot: []string{"Warning", tokenOnly}},
		{name: "a damaged password file, on every address", addr: tcp("0.0.0.0"), prepare: write(passwordFile, "garbage\n"),
			want: []string{"Warning: admin password: ", passwordFile, "refused until it is fixed", "sql-mcp admin reset-password --data-dir {dir}"}, wantNot: []string{exposed, "garbage"}},
		{name: "a directory in place of the password file", addr: tcp("127.0.0.1"), prepare: func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, passwordFile), 0o700); err != nil {
				t.Fatal(err)
			}
		}, want: []string{"Warning: admin password: ", passwordFile, "sql-mcp admin reset-password --data-dir {dir}"}, wantNot: []string{exposed}},
		{name: "the token file of an earlier version, nothing set", addr: tcp("127.0.0.1"), prepare: legacy,
			want: []string{"Warning: ", legacyTokenName + " is not read any more and its token opens nothing: the first visitor"}, wantNot: []string{"sqladmin_"}},
		{name: "the token file of an earlier version, a password set", addr: tcp("127.0.0.1"), prepare: both(legacy, passwordSet),
			want: []string{legacyTokenName + " is not read any more and its token opens nothing; you can delete it"}, wantNot: []string{"Warning", "sqladmin_"}},
		{name: "the token file of an earlier version, ADMIN_TOKEN", adminToken: adminToken, addr: tcp("127.0.0.1"), prepare: legacy,
			want: []string{legacyTokenName + " is not read any more"}, wantNot: []string{"Warning"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.prepare != nil {
				tc.prepare(t, dir)
			}
			guard, err := adminauth.Load(tc.adminToken, dir)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			logAdminAccess(log.New(&out, "", 0), guard, tc.addr, dir)

			logged := out.String()
			for _, want := range tc.want {
				want = strings.ReplaceAll(want, "{dir}", strconv.Quote(dir))
				if !strings.Contains(logged, want) {
					t.Errorf("the log lacks %q:\n%s", want, logged)
				}
			}
			for _, not := range tc.wantNot {
				if strings.Contains(logged, not) {
					t.Errorf("the log holds %q:\n%s", not, logged)
				}
			}
		})
	}
}
