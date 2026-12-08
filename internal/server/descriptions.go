package server

import (
	"strconv"
	"strings"

	"github.com/longkeyy/sqlx-mcp-server/internal/dsn"
)

// Base tool descriptions shared by the direct server and the gateway. The
// direct server and fixed-instance gateway endpoints append the
// DatabaseContext sentence; the multi-instance gateway appends guidance for
// its instance selector instead.
const (
	QueryDescription          = "Execute a read-oriented SQL query (SELECT, WITH, EXPLAIN, SHOW, DESCRIBE). Results are returned as compact JSON with columns plus row arrays."
	ExecuteDescription        = "Execute a write operation: DML (INSERT/UPDATE/DELETE), DDL (CREATE/ALTER/DROP), or call a stored procedure."
	ListObjectsDescription    = "List database objects (tables, views, procedures, functions) as JSON object records. Table series are collapsed into table_group entries; pass group_id to expand."
	DescribeObjectDescription = "Describe a database object (table, view, procedure, function) as JSON metadata."
)

// DatabaseContext identifies the database behind a set of tools. Its sentence
// is appended to every tool description so the model writes SQL for the right
// dialect. Database and Version are optional: callers that do not connect
// leave them empty and the sentence omits them.
type DatabaseContext struct {
	InstanceID string
	Database   string
	Driver     dsn.Driver
	Version    string
	Memo       string
}

// Describe renders the context, for example
// `Current database instance: bi; database: dw (Apache Doris 2.1.0, MySQL-compatible). Instance memo: "BI replica".`
func (c DatabaseContext) Describe() string {
	dialect := c.Driver.DisplayName()
	if version := strings.TrimSpace(c.Version); version != "" {
		dialect += " " + version
	}
	if family := c.Driver.CompatibleWith(); family != "" {
		dialect += ", " + family + "-compatible"
	}

	var b strings.Builder
	b.WriteString("Current database instance: ")
	b.WriteString(c.InstanceID)
	if database := strings.TrimSpace(c.Database); database != "" {
		b.WriteString("; database: ")
		b.WriteString(database)
	}
	b.WriteString(" (" + dialect + ").")
	if memo := strings.TrimSpace(c.Memo); memo != "" {
		// Quote the memo so it reads as data: embedded quotes, backslashes and
		// any remaining control characters are escaped instead of breaking the
		// surrounding description. Config normalizes memos to one line, but the
		// description is built from whatever the caller passed in.
		b.WriteString(" Instance memo: " + strconv.Quote(memo) + ".")
	}
	return b.String()
}

// ContextFromDSN describes an instance from its parsed DSN alone, without
// connecting, so the version stays unknown. SQLite reports its main schema
// name rather than the file path, matching the direct server and keeping
// filesystem paths out of tool descriptions.
func ContextFromDSN(instanceID, memo string, cfg *dsn.Config) DatabaseContext {
	database := cfg.Database
	if cfg.Driver == dsn.DriverSQLite {
		database = "main"
	}
	return DatabaseContext{InstanceID: instanceID, Database: database, Driver: cfg.Driver, Memo: memo}
}
