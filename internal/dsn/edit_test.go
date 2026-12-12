package dsn

import (
	"errors"
	"net/url"
	"sort"
	"strings"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
	"github.com/microsoft/go-mssqldb/msdsn"
)

func TestRedact(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
		had  bool
	}{
		{"password in the userinfo", "postgres://alice:s3cret@db:5432/app?sslmode=require", "postgres://alice@db:5432/app?sslmode=require", true},
		{"no password", "mysql://root@h:3306/", "mysql://root@h:3306/", false},
		{"empty password stays as written", "mysql://root:@h:3306/", "mysql://root:@h:3306/", false},
		{"no userinfo at all", "mysql://h:3306/db", "mysql://h:3306/db", false},
		{"escaped password and an option alias", "postgres://u:p%40ss@h/db?password=x&sslmode=disable", "postgres://u@h/db?sslmode=disable", true},
		{"key case", "postgres://u@h/db?PassWord=x", "postgres://u@h/db", true},
		{"escaped key", "postgres://u@h/db?pass%77ord=x", "postgres://u@h/db", true},
		{"empty option value is no secret", "postgres://u@h/db?password=", "postgres://u@h/db?password=", false},
		{"option without a value is no secret", "postgres://u@h/db?password&x=1", "postgres://u@h/db?password&x=1", false},
		{"every credential option goes", "postgres://u@h/db?sslpassword=k&token=t&api_key=a&secret=s&client_secret=c&access_token=at&auth_token=ut&apikey=ak&passwd=p&pass=q&pwd=r", "postgres://u@h/db", true},
		{"the others stay in order", "postgres://u@h/db?sslmode=require&password=x&application_name=a", "postgres://u@h/db?sslmode=require&application_name=a", true},
		{"repeated option", "postgres://u@h/db?password=a&password=b&x=1", "postgres://u@h/db?x=1", true},
		{"raw @ in the password: the userinfo ends at the last one", "postgres://u:p@ss@h/db", "postgres://u@h/db", true},
		{"colon in the password: it starts after the first", "postgres://u:a:b@h/db", "postgres://u@h/db", true},
		{"escaped @ in the user name", "postgres://u%40x:pw@h/db", "postgres://u%40x@h/db", true},
		{"IPv6 host", "postgres://u:p@[::1]:5432/db", "postgres://u@[::1]:5432/db", true},
		{"@ in the path is no userinfo", "postgres://h/db@x", "postgres://h/db@x", false},
		{"@ in the path after a userinfo", "postgres://u:p@h/db@x", "postgres://u@h/db@x", true},
		{"password without a user name", "postgres://:pw@h/db", "postgres://h/db", true},
		{"sqlserver keeps database", "sqlserver://sa:pw@h:1433/INST?database=x&password=y", "sqlserver://sa@h:1433/INST?database=x", true},
		{"clickhouse", "clickhouse://default:pw@h:9000/db?secure=true", "clickhouse://default@h:9000/db?secure=true", true},
		{"sqlite has no credentials", "sqlite:///data/a.db?mode=ro", "sqlite:///data/a.db?mode=ro", false},
		{"sqlite in memory", "sqlite://:memory:", "sqlite://:memory:", false},
		{"bare question mark", "postgres://u:pw@h/db?", "postgres://u@h/db", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, had, err := Redact(tc.raw)
			if err != nil {
				t.Fatalf("Redact(%q) failed: %v", tc.raw, err)
			}
			if got != tc.want || had != tc.had {
				t.Errorf("Redact(%q) = %q, %v; want %q, %v", tc.raw, got, had, tc.want, tc.had)
			}
		})
	}
}

// Check against the drivers without opening a network connection.
func TestEditDriverCredentials(t *testing.T) {
	t.Run("PostgreSQL", func(t *testing.T) {
		const raw = "postgres://alice@db/app?%20password%09=old-value&sslmode=disable"
		cfg, err := pq.NewConfig(raw)
		if err != nil || cfg.Password != "old-value" {
			t.Fatalf("driver did not read the password: %v", err)
		}
		shown, had, err := Redact(raw)
		if err != nil || !had || shown != "postgres://alice@db/app?sslmode=disable" {
			t.Fatal("the edit view must omit the password")
		}
		merged, err := KeepSecrets(raw, "postgres://alice:new-value@db/app")
		if err != nil || strings.Contains(merged, "old-value") {
			t.Fatal("a typed password must replace the saved password option")
		}
	})
	t.Run("SQL Server", func(t *testing.T) {
		const raw = "sqlserver://alice:login@db?database=app&Change+Password=other-value"
		cfg, err := msdsn.Parse(raw)
		if err != nil || cfg.ChangePassword != "other-value" {
			t.Fatalf("driver did not read the change password option: %v", err)
		}
		shown, had, err := Redact(raw)
		if err != nil || !had || shown != "sqlserver://alice@db?database=app" {
			t.Fatal("the edit view must omit both credentials")
		}
		merged, err := KeepSecrets(raw, "sqlserver://alice:updated@db?database=app")
		if err != nil {
			t.Fatal(err)
		}
		cfg, err = msdsn.Parse(merged)
		if err != nil || cfg.Password != "updated" || cfg.ChangePassword != "other-value" {
			t.Fatal("the login password and change password option are separate credentials")
		}
	})
}

func TestRedactRefusesWhatItCannotTakeApart(t *testing.T) {
	for _, raw := range []string{
		"",
		"u:pw@h/db",
		"postgres://u:pw@h/db#password=x",
		"postgres://u@h/db?a=1;password=x",
		"postgres://u:pw@h/db?a=1#frag",
		"://u:pw@h/db",
		"1db://u:pw@h/db",
		"my db://u:pw@h/db",
	} {
		if got, _, err := Redact(raw); !errors.Is(err, ErrUnshowable) || got != "" {
			t.Errorf("Redact(%q) = %q, %v; want ErrUnshowable and nothing shown", raw, got, err)
		}
	}
}

func TestKeepSecrets(t *testing.T) {
	tests := []struct {
		name         string
		stored, next string
		want         string
	}{
		{"the password follows a new address", "postgres://alice:pw@h/db", "postgres://alice@h2:5433/db", "postgres://alice:pw@h2:5433/db"},
		{"empty password after the colon", "postgres://alice:pw@h/db", "postgres://alice:@h/db", "postgres://alice:pw@h/db"},
		{"a typed password wins", "postgres://alice:pw@h/db", "postgres://alice:new@h/db", "postgres://alice:new@h/db"},
		{"user name cleared", "postgres://alice:pw@h/db", "postgres://h/db", "postgres://:pw@h/db"},
		{"nothing stored, nothing added", "postgres://alice@h/db", "postgres://alice@h/db2", "postgres://alice@h/db2"},
		{"the escaped form is kept as written", "postgres://alice:p%40ss@h/db", "postgres://alice@h/db", "postgres://alice:p%40ss@h/db"},
		{"colon in the stored password", "postgres://alice:a:b@h/db", "postgres://alice@h/db", "postgres://alice:a:b@h/db"},
		{"credential option is added at the end", "postgres://alice:pw@h/db?sslpassword=k", "postgres://alice@h/db?sslmode=require", "postgres://alice:pw@h/db?sslmode=require&sslpassword=k"},
		{"a typed option wins", "postgres://alice@h/db?sslpassword=k", "postgres://alice@h/db?sslpassword=new", "postgres://alice@h/db?sslpassword=new"},
		{"a typed option wins whatever its key is written like", "postgres://u@h/db?PassWord=old", "postgres://u@h/db?pass%77ord=new", "postgres://u@h/db?pass%77ord=new"},
		{"an empty option takes the stored value in its place", "postgres://u@h/db?token=old", "postgres://u@h/db?token=", "postgres://u@h/db?token=old"},
		{"repeated stored options keep their order", "postgres://u@h/db?token=a&x=1&token=b", "postgres://u@h/db?x=2", "postgres://u@h/db?x=2&token=a&token=b"},
		{"a new userinfo password beats a stored alias", "postgres://u@h/db?password=old", "postgres://u:new@h/db", "postgres://u:new@h/db"},
		{"a new alias beats a stored userinfo password", "postgres://u:old@h/db", "postgres://u@h/db?password=new", "postgres://u@h/db?password=new"},
		{"a stored alias is kept", "postgres://u@h/db?password=old", "postgres://u@h/db", "postgres://u@h/db?password=old"},
		{"stored aliases follow the other options", "postgres://u@h/db?pwd=old&x=1", "postgres://u@h/db?x=2", "postgres://u@h/db?x=2&pwd=old"},
		{"userinfo password and alias both stay", "postgres://u:a@h/db?password=b", "postgres://u@h/db", "postgres://u:a@h/db?password=b"},
		{"an empty alias does not shadow the carried password", "postgres://u:old@h/db", "postgres://u@h/db?password=", "postgres://u:old@h/db"},
		{"bare question mark", "postgres://u:pw@h/db?x=1", "postgres://u@h/db?", "postgres://u:pw@h/db"},
		{"into sqlite nothing is carried", "postgres://u:pw@h/db", "sqlite:///a.db", "sqlite:///a.db"},
		{"from sqlite there is nothing to carry", "sqlite:///a.db", "postgres://u@h/db", "postgres://u@h/db"},
		{"another driver family: the password goes, the options stay behind", "postgres://u:pw@h/db?sslpassword=k", "mysql://u@h:3306/db", "mysql://u:pw@h:3306/db"},
		{"same driver family, other name", "postgres://u:pw@h/db?sslpassword=k", "cockroach://u@h:26257/db", "cockroach://u:pw@h:26257/db?sslpassword=k"},
		{"mysql to mariadb", "mysql://u:pw@h/db", "mariadb://u@h/db", "mariadb://u:pw@h/db"},
		{"sqlserver", "sqlserver://sa:pw@h:1433/INST?database=x&password=y", "sqlserver://sa@h2:1433/INST?database=x", "sqlserver://sa:pw@h2:1433/INST?database=x&password=y"},
		{"unknown driver: only the password", "foo+bar://u:pw@h/db?token=x", "foo+bar://u@h/db", "foo+bar://u:pw@h/db"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := KeepSecrets(tc.stored, tc.next)
			if err != nil {
				t.Fatalf("KeepSecrets(%q, %q) failed: %v", tc.stored, tc.next, err)
			}
			if got != tc.want {
				t.Errorf("KeepSecrets(%q, %q) = %q; want %q", tc.stored, tc.next, got, tc.want)
			}
		})
	}
}

func TestEditedPasswordReachesDriver(t *testing.T) {
	for _, tc := range []struct {
		name, stored, draft, want string
	}{
		{"SQL Server query password and blank field", "sqlserver://sa@db:1433?database=app&Password=saved", "sqlserver://sa:@db:1434/?database=app", "saved"},
		{"SQL Server empty query password", "sqlserver://sa@db?password=", "sqlserver://sa:@db:1434/?password=", ""},
		{"SQL Server new query password", "sqlserver://sa:saved@db", "sqlserver://sa:@db?password=updated", "updated"},
		{"SQL Server new password and empty option", "sqlserver://sa@db", "sqlserver://sa:updated@db?password=", "updated"},
		{"MySQL query password", "mysql://user:saved@db/app", "mysql://user@db/app?password=p%2B%40+word&timeout=5s", "p+@ word"},
		{"Postgres query alias", "postgres://user:saved@db/app", "postgres://user@db/app?pwd=updated", "updated"},
		{"Postgres mixed case", "postgres://user:saved@db/app", "postgres://user@db/app?PassWord=updated", "updated"},
		{"ClickHouse query alias", "clickhouse://user:saved@db/app", "clickhouse://user@db/app?pass=updated", "updated"},
		{"ClickHouse blank option and typed password", "clickhouse://user:saved@db/app", "clickhouse://user:updated@db/app?password=", "updated"},
		{"ClickHouse repeated credential order", "clickhouse://user@db/app?password=&password=later", "clickhouse://user:@db/app?password=", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merged, err := KeepSecrets(tc.stored, tc.draft)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := Parse(merged)
			if err != nil {
				t.Fatal(err)
			}
			var got string
			switch Driver(cfg.SQLDriver) {
			case DriverMSSQL:
				c, err := msdsn.Parse(cfg.ConnStr)
				if err != nil {
					t.Fatal(err)
				}
				got = c.Password
			case DriverMySQL:
				c, err := mysql.ParseDSN(cfg.ConnStr)
				if err != nil {
					t.Fatal(err)
				}
				got = c.Passwd
				if c.Timeout == 0 || c.Params["password"] != "" {
					t.Error("only the timeout should remain a driver option")
				}
			case DriverPostgres:
				c, err := pq.NewConfig(cfg.ConnStr)
				if err != nil {
					t.Fatal(err)
				}
				got = c.Password
			case DriverClickHouse:
				c, err := clickhouse.ParseDSN(cfg.ConnStr)
				if err != nil {
					t.Fatal(err)
				}
				got = c.Auth.Password
			default:
				t.Fatalf("unexpected driver %q", cfg.SQLDriver)
			}
			if got != tc.want {
				t.Error("driver did not receive the expected login password")
			}
		})
	}
}

func TestKeepSecretsRejectsAmbiguousReplacement(t *testing.T) {
	for _, draft := range []string{
		"postgres://alice:one@db/app?password=two",
		"mysql://alice@db/app?password=one&pwd=two",
		"mysql://alice@db/app?password=invalid%",
	} {
		if got, err := KeepSecrets("postgres://alice:saved@db/app", draft); err == nil || got != "" {
			t.Error("an ambiguous or malformed password replacement must not be saved")
		}
	}
}

func TestKeepSecretsRefusesWhatItCannotTakeApart(t *testing.T) {
	good := "postgres://u:pw@h/db"
	for _, raw := range []string{"", "no-scheme", "postgres://u@h/db#x", "postgres://u@h/db?a=1;b=2"} {
		if got, err := KeepSecrets(good, raw); !errors.Is(err, ErrUnshowable) || got != "" {
			t.Errorf("KeepSecrets(stored, %q) = %q, %v; want ErrUnshowable", raw, got, err)
		}
		if got, err := KeepSecrets(raw, good); !errors.Is(err, ErrUnshowable) || got != "" {
			t.Errorf("KeepSecrets(%q, next) = %q, %v; want ErrUnshowable", raw, got, err)
		}
	}
}

// canonical writes a DSN the way the drivers read it: the order of the options
// does not matter, the text of the credentials does.
func canonical(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", raw, err)
	}
	password, _ := u.User.Password()
	pairs := strings.Split(u.RawQuery, "&")
	sort.Strings(pairs)
	return strings.Join([]string{u.Scheme, u.User.Username(), password, u.Host, u.EscapedPath(), strings.Join(pairs, "&")}, "|")
}

// TestRedactThenKeepSecretsRestoresTheConnection builds a few thousand DSNs and
// checks the two promises of the pair: what Redact shows holds no secret, and
// what KeepSecrets adds back to it is the DSN that was stored.
func TestRedactThenKeepSecretsRestoresTheConnection(t *testing.T) {
	schemes := []string{"postgres", "mysql", "sqlserver", "clickhouse", "cockroach", "mariadb"}
	users := []string{"", "u", "u%40x"}
	passwords := []string{"", "PW1", "P%40SS1", "A:B1", "P@SS1"}
	hosts := []string{"h", "h:3306", "[::1]:5432"}
	paths := []string{"", "/db", "/db@x"}
	queries := []struct {
		text    string
		secrets []string
	}{
		{"", nil},
		{"sslmode=require", nil},
		{"password=OLDPW1", []string{"OLDPW1"}},
		{"PassWord=OLDPW2&x=1", []string{"OLDPW2"}},
		{"x=1&sslpassword=KEY1&token=TOK1", []string{"KEY1", "TOK1"}},
		{"token=", nil},
		{"pwd=OLDA1&pwd=OLDB1", []string{"OLDA1", "OLDB1"}},
	}
	checked := 0
	for _, scheme := range schemes {
		for _, user := range users {
			for _, password := range passwords {
				for _, host := range hosts {
					for _, path := range paths {
						for _, query := range queries {
							raw := scheme + "://"
							if user != "" || password != "" {
								raw += user
								if password != "" {
									raw += ":" + password
								}
								raw += "@"
							}
							raw += host + path
							if query.text != "" {
								raw += "?" + query.text
							}
							if _, err := Parse(raw); err != nil {
								continue
							}
							secrets := append([]string{}, query.secrets...)
							if password != "" {
								secrets = append(secrets, password)
							}
							shown, had, err := Redact(raw)
							if err != nil {
								t.Fatalf("Redact(%q): %v", raw, err)
							}
							for _, secret := range secrets {
								if strings.Contains(shown, secret) {
									t.Fatalf("Redact(%q) = %q still holds %q", raw, shown, secret)
								}
							}
							if had != (len(secrets) > 0) {
								t.Fatalf("Redact(%q) hadSecret=%v with secrets %v", raw, had, secrets)
							}
							back, err := KeepSecrets(raw, shown)
							if err != nil {
								t.Fatalf("KeepSecrets(%q, %q): %v", raw, shown, err)
							}
							if canonical(t, back) != canonical(t, raw) {
								t.Fatalf("KeepSecrets(%q, %q) = %q; want the stored connection back", raw, shown, back)
							}
							checked++
						}
					}
				}
			}
		}
	}
	if checked < 1000 {
		t.Fatalf("only %d DSNs checked; the generator is broken", checked)
	}
}
