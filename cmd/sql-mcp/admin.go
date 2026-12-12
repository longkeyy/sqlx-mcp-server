package main

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/longkeyy/sqlx-mcp-server/internal/adminauth"
	"github.com/longkeyy/sqlx-mcp-server/internal/config"
)

// defaultDataDir is where serve, and the admin command, keep their files when
// no data directory is configured.
const defaultDataDir = "data"

// maxPasswordLine bounds what is read from standard input: the longest password
// is MaxPasswordLength characters of at most four bytes each, plus the line break.
const maxPasswordLine = 4*adminauth.MaxPasswordLength + 2

var errNoPassword = errors.New("no password was given on standard input")

// runAdmin runs "sql-mcp admin reset-password". It works on the password file in
// the data directory and on nothing else: it opens no database, creates no
// directory, reads no setting of serve and starts no server. Results go to
// stdout and errors to stderr, plainly, since a person reads them.
//
// Without --password-stdin the password is forgotten, and the next visitor to
// the management UI chooses one. With it, the password is set from the first line
// of stdin, so that nobody can choose it first.
func runAdmin(cfg *config.AppConfig, stdin io.Reader, stdout, stderr io.Writer) int {
	dataDir := cmp.Or(cfg.DataDir, defaultDataDir)
	if !cfg.PasswordStdin {
		return forgetPassword(dataDir, stdout, stderr)
	}
	return setPassword(dataDir, cfg.AuthToken, stdin, stdout, stderr)
}

func forgetPassword(dataDir string, stdout, stderr io.Writer) int {
	path, removed, err := adminauth.RemovePassword(dataDir)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return exitRuntime
	}
	if !removed {
		fmt.Fprintf(stdout, "There is no admin password file at %s; nothing was removed.\n"+
			"If you expected one, check --data-dir (or DATA_DIR).\n", path)
		return exitOK
	}
	fmt.Fprintf(stdout, "Removed %s.\n"+
		"Every session has ended. Unless ADMIN_TOKEN is set, the first visitor to the management UI now chooses\n"+
		"the password; to choose it yourself instead, run this command again with --password-stdin.\n", path)
	return exitOK
}

func setPassword(dataDir, mcpToken string, stdin io.Reader, stdout, stderr io.Writer) int {
	password, err := readPasswordLine(stdin)
	if err == nil {
		err = adminauth.CheckPassword(password, mcpToken)
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return exitUsage
	}
	path, err := adminauth.WritePassword(dataDir, password, mcpToken)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return exitRuntime
	}
	fmt.Fprintf(stdout, "Set the admin password in %s.\n"+
		"Every session has ended; sign in to the management UI with the new password.\n", path)
	return exitOK
}

// readPasswordLine returns the first line of r without its line break. Nothing
// else is taken off: blanks, and every character, belong to the password. A
// missing reader is an empty one.
func readPasswordLine(r io.Reader) (string, error) {
	if r == nil {
		return "", errNoPassword
	}
	line, err := bufio.NewReader(io.LimitReader(r, maxPasswordLine+1)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read the password from standard input: %w", err)
	}
	if len(line) > maxPasswordLine {
		return "", errors.New("the line on standard input is too long to be a password")
	}
	line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	if line == "" {
		return "", errNoPassword
	}
	return line, nil
}
