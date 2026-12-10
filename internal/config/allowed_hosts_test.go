package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseArgsReadsAllowedHosts(t *testing.T) {
	config, err := ParseArgs([]string{"serve"}, map[string]string{
		envAllowedHosts: " mcp.example.com, Example.org:8443 ,[::1]:8088,192.0.2.7,, ::1 ",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"mcp.example.com", "Example.org:8443", "[::1]:8088", "192.0.2.7", "::1"}
	if !reflect.DeepEqual(config.AllowedHosts, want) {
		t.Fatalf("AllowedHosts = %q, want %q", config.AllowedHosts, want)
	}

	config, err = ParseArgs([]string{"serve", "--allowed-hosts", "cli.example.com"}, map[string]string{envAllowedHosts: "env.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(config.AllowedHosts, []string{"cli.example.com"}) {
		t.Fatalf("the flag should win over the environment, got %q", config.AllowedHosts)
	}

	// The legacy startup without a subcommand is serve, so it takes the setting too.
	config, err = ParseArgs([]string{"--listen", "127.0.0.1:0", "--dsn", "sqlite://:memory:"}, map[string]string{envAllowedHosts: "mcp.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(config.AllowedHosts, []string{"mcp.example.com"}) {
		t.Fatalf("legacy HTTP startup ignored ALLOWED_HOSTS: %q", config.AllowedHosts)
	}

	for _, env := range []map[string]string{nil, {envAllowedHosts: ""}, {envAllowedHosts: " , ,"}} {
		config, err = ParseArgs([]string{"serve"}, env)
		if err != nil {
			t.Fatal(err)
		}
		if len(config.AllowedHosts) != 0 {
			t.Fatalf("env %v: AllowedHosts = %q, want none", env, config.AllowedHosts)
		}
	}
}

func TestParseArgsRejectsBadAllowedHosts(t *testing.T) {
	for _, entry := range []string{
		"https://mcp.example.com",
		"mcp.example.com/mcp",
		"mcp.example.com:8088/mcp",
		"user:secret@mcp.example.com",
		"*.example.com",
		"mcp .example.com",
		"mcp.example.com:0",
		"mcp.example.com:99999",
		// The library compares ports as text, so a port written with leading
		// zeros would be accepted here and never match the Host a client sends.
		"mcp.example.com:08088",
		"mcp.example.com:0080",
		"[::1]:00443",
		"mcp.example.com:http",
		"mcp.example.com:",
		":8088",
		"a:b:c",
		"[::1",
		"::1]",
		"[mcp.example.com]:8088",
		"fe80::1%eth0",
		"mcp.example.com?x=1",
		"mcp.example.com#top",
		strings.Repeat("a", 254),
	} {
		for _, args := range [][]string{
			{"serve", "--allowed-hosts", "ok.example.com," + entry},
			{"--listen", "127.0.0.1:0", "--dsn", "sqlite://:memory:", "--allowed-hosts", entry},
		} {
			_, err := ParseArgs(args, nil)
			if err == nil {
				t.Errorf("%q: accepted as an allowed host", entry)
				continue
			}
			if !strings.Contains(err.Error(), "ALLOWED_HOSTS") || !strings.Contains(err.Error(), "--allowed-hosts") {
				t.Errorf("%q: the error should name the setting: %v", entry, err)
			}
		}
		if _, err := ParseArgs([]string{"serve"}, map[string]string{envAllowedHosts: entry}); err == nil {
			t.Errorf("%q: accepted in ALLOWED_HOSTS", entry)
		}
	}

	// An entry may be a pasted URL with a credential in it: the error never
	// quotes one.
	for _, entry := range []string{"https://user:canary-secret@canary-host.example/path", "canary-*.example", "canary host"} {
		_, err := ParseArgs([]string{"serve", "--allowed-hosts", entry}, nil)
		if err == nil || strings.Contains(err.Error(), "canary") || strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: want an error that does not echo the entry, got %v", entry, err)
		}
	}

	// stdio opens no listener, so a shared .env with a bad value must not stop it.
	config, err := ParseArgs([]string{"stdio", "--dsn", "sqlite://:memory:", "--allowed-hosts", "https://x"}, nil)
	if err != nil {
		t.Fatalf("stdio rejected a setting it does not use: %v", err)
	}
	if len(config.AllowedHosts) != 0 {
		t.Fatalf("stdio kept AllowedHosts %q", config.AllowedHosts)
	}
}

func TestUsageNamesAllowedHosts(t *testing.T) {
	var out strings.Builder
	Usage(&out)
	for _, want := range []string{"--allowed-hosts", "ALLOWED_HOSTS"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("usage does not mention %s", want)
		}
	}
}
