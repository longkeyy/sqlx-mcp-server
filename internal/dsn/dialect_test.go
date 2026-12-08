package dsn

import "testing"

func TestDriverDialect(t *testing.T) {
	tests := []struct {
		driver     Driver
		name       string
		compatible string
	}{
		{DriverMySQL, "MySQL", ""},
		{DriverMariaDB, "MariaDB", "MySQL"},
		{DriverPercona, "Percona Server for MySQL", "MySQL"},
		{DriverTiDB, "TiDB", "MySQL"},
		{DriverDoris, "Apache Doris", "MySQL"},
		{DriverOceanBase, "OceanBase", "MySQL"},
		{DriverStarRocks, "StarRocks", "MySQL"},
		{DriverPostgres, "PostgreSQL", ""},
		{DriverCockroach, "CockroachDB", "PostgreSQL"},
		{DriverGreenplum, "Greenplum", "PostgreSQL"},
		{DriverOpenGauss, "openGauss", "PostgreSQL"},
		{DriverMogDB, "MogDB", "PostgreSQL"},
		{DriverSQLite, "SQLite", ""},
		{DriverMSSQL, "SQL Server", ""},
		{DriverClickHouse, "ClickHouse", ""},
		{Driver("other"), "SQL", ""},
	}
	for _, tt := range tests {
		if got := tt.driver.DisplayName(); got != tt.name {
			t.Errorf("%q.DisplayName() = %q, want %q", tt.driver, got, tt.name)
		}
		if got := tt.driver.CompatibleWith(); got != tt.compatible {
			t.Errorf("%q.CompatibleWith() = %q, want %q", tt.driver, got, tt.compatible)
		}
	}
}

// Every scheme Parse accepts must have a real display name, so a driver added
// to detectDriver cannot silently fall back to the generic "SQL" label.
func TestEveryParsedDriverHasDisplayName(t *testing.T) {
	for _, scheme := range driverSchemes {
		if name := scheme.driver.DisplayName(); name == "SQL" {
			t.Errorf("driver %q (scheme %q) has no display name", scheme.driver, scheme.prefix)
		}
	}
}

func TestParseSQLServerDatabaseComesFromQuery(t *testing.T) {
	tests := []struct {
		raw  string
		want string
	}{
		// go-mssqldb reads the URL path as the server instance name.
		{"sqlserver://sa:secret@db:1433/SQLEXPRESS?database=sales", "sales"},
		{"sqlserver://sa:secret@db:1433?database=sales&encrypt=disable", "sales"},
		{"sqlserver://sa:secret@db:1433/SQLEXPRESS", ""},
	}
	for _, tt := range tests {
		cfg, err := Parse(tt.raw)
		if err != nil {
			t.Fatalf("Parse(%q): %v", Mask(tt.raw), err)
		}
		if cfg.Database != tt.want {
			t.Errorf("Parse(%q).Database = %q, want %q", Mask(tt.raw), cfg.Database, tt.want)
		}
	}
}
