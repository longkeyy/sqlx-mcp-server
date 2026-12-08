package dsn

// dialects holds each driver's product name and, for engines derived from
// another dialect, the family whose SQL they accept.
var dialects = map[Driver]struct{ name, compatible string }{
	DriverMySQL:      {"MySQL", ""},
	DriverMariaDB:    {"MariaDB", "MySQL"},
	DriverPercona:    {"Percona Server for MySQL", "MySQL"},
	DriverTiDB:       {"TiDB", "MySQL"},
	DriverDoris:      {"Apache Doris", "MySQL"},
	DriverOceanBase:  {"OceanBase", "MySQL"},
	DriverStarRocks:  {"StarRocks", "MySQL"},
	DriverPostgres:   {"PostgreSQL", ""},
	DriverCockroach:  {"CockroachDB", "PostgreSQL"},
	DriverGreenplum:  {"Greenplum", "PostgreSQL"},
	DriverOpenGauss:  {"openGauss", "PostgreSQL"},
	DriverMogDB:      {"MogDB", "PostgreSQL"},
	DriverSQLite:     {"SQLite", ""},
	DriverMSSQL:      {"SQL Server", ""},
	DriverClickHouse: {"ClickHouse", ""},
}

// DisplayName returns the product name shown for this driver in tool
// descriptions, results and the instance APIs, or "SQL" for an unknown driver.
func (d Driver) DisplayName() string {
	if dialect, ok := dialects[d]; ok {
		return dialect.name
	}
	return "SQL"
}

// CompatibleWith names the dialect family a derived engine follows ("MySQL" or
// "PostgreSQL"), so a model that knows little about the engine can fall back
// to that family's syntax. It is empty for MySQL and PostgreSQL themselves and
// for dialects of their own.
func (d Driver) CompatibleWith() string {
	return dialects[d].compatible
}
