package tokens

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// instanceList stands in for the instance registry: it names the instances
// that exist.
func instanceList(ids ...string) func(context.Context) ([]string, error) {
	return func(context.Context) ([]string, error) { return ids, nil }
}

func openScopedManager(t *testing.T, ids ...string) *Manager {
	t.Helper()
	manager, err := Open(t.TempDir(), "", WithInstanceIDs(instanceList(ids...)))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	return manager
}

func mustCreateScoped(t *testing.T, manager *Manager, name string, allowExecute bool, instances []string) (record, string) {
	t.Helper()
	rec, secret, err := manager.createToken(context.Background(), name, allowExecute, instances)
	if err != nil {
		t.Fatalf("createToken(%q, %q): %v", name, instances, err)
	}
	return rec, secret
}

func TestTokenLimitedToInstancesReachesOnlyThose(t *testing.T) {
	manager := openScopedManager(t, "app", "reporting", "sales")
	rec, secret := mustCreateScoped(t, manager, "agent", true, []string{" Sales ", "app", "APP"})
	if rec.AllInstances || !reflect.DeepEqual(rec.Instances, []string{"app", "sales"}) {
		t.Fatalf("scope = all %v, %q; want app and sales", rec.AllInstances, rec.Instances)
	}

	for _, instance := range []string{"app", "sales"} {
		for _, tool := range []string{"query", "execute"} {
			if err := manager.Authorize(secret, instance, tool); err != nil {
				t.Errorf("Authorize(%q, %s) = %v, want nil", instance, tool, err)
			}
		}
	}
	// Discovery targets no instance and lists only what the token reaches. Any
	// other call names one: a missing name must not stand for "any".
	if err := manager.Authorize(secret, "", "list_instances"); err != nil {
		t.Errorf("Authorize(\"\", list_instances) = %v, want nil", err)
	}
	for _, tool := range []string{"query", "execute", "list_objects", "describe_object", "LIST_INSTANCES", ""} {
		if err := manager.Authorize(secret, "", tool); !errors.Is(err, ErrForbidden) {
			t.Errorf("Authorize(\"\", %q) = %v, want ErrForbidden", tool, err)
		}
	}
	// Naming an instance does not turn the call into discovery.
	if err := manager.Authorize(secret, "reporting", "list_instances"); !errors.Is(err, ErrForbidden) {
		t.Errorf("Authorize(reporting, list_instances) = %v, want ErrForbidden", err)
	}
	// IDs match exactly, as the registry resolves them.
	for _, instance := range []string{"reporting", "ghost", "APP"} {
		err := manager.Authorize(secret, instance, "query")
		if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), instance) {
			t.Errorf("Authorize(%q) = %v, want ErrForbidden naming the instance", instance, err)
		}
	}

	scope, err := manager.Scope(secret)
	if err != nil {
		t.Fatalf("Scope: %v", err)
	}
	for instance, want := range map[string]bool{"app": true, "sales": true, "reporting": false, "ghost": false} {
		if got := scope.Allows(instance); got != want {
			t.Errorf("Allows(%q) = %v, want %v", instance, got, want)
		}
	}

	records, err := manager.list(context.Background())
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(records) != 1 || records[0].AllInstances || !reflect.DeepEqual(records[0].Instances, []string{"app", "sales"}) {
		t.Fatalf("listed = %+v, want the agent token limited to app and sales", records)
	}
}

func TestScopedTokenStillNeedsAllowExecute(t *testing.T) {
	manager := openScopedManager(t, "app")
	_, secret := mustCreateScoped(t, manager, "reader", false, []string{"app"})
	if err := manager.Authorize(secret, "app", "execute"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("execute on app = %v, want ErrForbidden", err)
	}
}

func TestTokenForAllInstancesReachesInstancesAddedLater(t *testing.T) {
	manager := openScopedManager(t, "app")
	rec, secret := mustCreateScoped(t, manager, "all", false, nil)
	if !rec.AllInstances || len(rec.Instances) != 0 {
		t.Fatalf("scope = all %v, %q; want all instances", rec.AllInstances, rec.Instances)
	}
	for _, instance := range []string{"app", "added-later", ""} {
		if err := manager.Authorize(secret, instance, "query"); err != nil {
			t.Errorf("Authorize(%q) = %v, want nil", instance, err)
		}
	}
	scope, err := manager.Scope(secret)
	if err != nil {
		t.Fatalf("Scope: %v", err)
	}
	if !scope.Allows("added-later") {
		t.Fatal("a token for all instances must reach one added later")
	}
}

func TestCreateTokenRejectsBadInstanceScopes(t *testing.T) {
	ctx := context.Background()
	manager := openScopedManager(t, "app")
	for name, instances := range map[string][]string{
		"empty list": {},
		"blank id":   {" "},
		"unknown id": {"app", "ghost"},
	} {
		_, _, err := manager.createToken(ctx, "agent", false, instances)
		if !isValidationError(err) {
			t.Errorf("%s: err = %v, want a validation error", name, err)
		}
	}
	_, _, err := manager.createToken(ctx, "agent", false, []string{"ghost"})
	if err == nil || !strings.Contains(err.Error(), `"ghost"`) {
		t.Fatalf("unknown instance error = %v, want it named", err)
	}

	// Nothing was stored, so anonymous bootstrap access goes on.
	records, err := manager.list(ctx)
	if err != nil || len(records) != 0 {
		t.Fatalf("list = %v, %v; want no tokens", records, err)
	}
	if err := manager.Authorize("", "app", "query"); err != nil {
		t.Fatalf("bootstrap access ended by a refused token: %v", err)
	}
}

func TestCreateTokenWithoutInstanceListKnowsNoInstance(t *testing.T) {
	manager, _ := openTestManager(t, "")
	_, _, err := manager.createToken(context.Background(), "agent", false, []string{"app"})
	if !isValidationError(err) {
		t.Fatalf("err = %v, want a validation error", err)
	}
}

func TestCreateTokenFailsWhenInstancesCannotBeListed(t *testing.T) {
	manager, err := Open(t.TempDir(), "", WithInstanceIDs(func(context.Context) ([]string, error) {
		return nil, errors.New("instance store down")
	}))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = manager.Close() })

	_, _, err = manager.createToken(context.Background(), "agent", false, []string{"app"})
	if err == nil || isValidationError(err) {
		t.Fatalf("err = %v, want a server-side failure", err)
	}
	// A token for all instances needs no list.
	if _, _, err := manager.createToken(context.Background(), "all", false, nil); err != nil {
		t.Fatalf("token for all instances: %v", err)
	}
}

func TestRevokeRemovesTheInstanceScope(t *testing.T) {
	ctx := context.Background()
	manager := openScopedManager(t, "app", "sales")
	rec, _ := mustCreateScoped(t, manager, "agent", false, []string{"app", "sales"})
	if removed, err := manager.revokeToken(ctx, rec.ID); err != nil || !removed {
		t.Fatalf("revokeToken = %v, %v", removed, err)
	}
	var rows int
	if err := manager.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM token_instances WHERE token_id = ?`, rec.ID).Scan(&rows); err != nil {
		t.Fatalf("count scope rows: %v", err)
	}
	if rows != 0 {
		t.Fatalf("%d scope rows outlived the token", rows)
	}
}

func TestForgetInstanceRemovesItsGrants(t *testing.T) {
	ctx := context.Background()
	manager := openScopedManager(t, "app", "sales")
	_, both := mustCreateScoped(t, manager, "both", false, []string{"app", "sales"})
	appOnlyRec, appOnly := mustCreateScoped(t, manager, "app-only", false, []string{"app"})
	_, all := mustCreateScoped(t, manager, "all", false, nil)

	if err := manager.ForgetInstance(ctx, "app"); err != nil {
		t.Fatalf("ForgetInstance: %v", err)
	}
	if err := manager.Authorize(both, "sales", "query"); err != nil {
		t.Errorf("both on sales = %v, want nil", err)
	}
	// An instance created later as app is a different one: no grant carries
	// over to it.
	for _, secret := range []string{both, appOnly} {
		if err := manager.Authorize(secret, "app", "query"); !errors.Is(err, ErrForbidden) {
			t.Errorf("forgotten app = %v, want ErrForbidden", err)
		}
	}
	if err := manager.Authorize(all, "app", "query"); err != nil {
		t.Errorf("all on app = %v, want nil", err)
	}
	// Losing its last instance leaves a token with none, never with all.
	scope, err := manager.Scope(appOnly)
	if err != nil {
		t.Fatalf("Scope: %v", err)
	}
	if scope.Allows("app") || scope.Allows("sales") || scope.Allows("other") {
		t.Fatal("a token whose instances are gone must reach nothing")
	}
	records, err := manager.list(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, rec := range records {
		if rec.ID == appOnlyRec.ID && (rec.AllInstances || len(rec.Instances) != 0) {
			t.Fatalf("app-only after forget = %+v, want no instances", rec)
		}
	}

	if err := manager.ForgetInstance(ctx, "never-granted"); err != nil {
		t.Fatalf("ForgetInstance of an ID without grants: %v", err)
	}
}

func TestScopeFollowsAuthentication(t *testing.T) {
	manager, _ := openTestManager(t, "")
	scope, err := manager.Scope("")
	if err != nil || !scope.Allows("app") {
		t.Fatalf("bootstrap scope = %v, %v; want every instance", scope, err)
	}
	mustCreateToken(t, manager, "reader", false)
	for _, token := range []string{"", "wrong"} {
		if _, err := manager.Scope(token); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("Scope(%q) = %v, want ErrUnauthorized", token, err)
		}
	}

	legacy, _ := openTestManager(t, "legacy-secret")
	if scope, err := legacy.Scope("legacy-secret"); err != nil || !scope.Allows("app") {
		t.Fatalf("legacy scope = %v, %v; want every instance", scope, err)
	}

	if err := manager.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := manager.Scope("x"); !errors.Is(err, ErrClosed) {
		t.Errorf("Scope after Close = %v, want ErrClosed", err)
	}
	if err := manager.ForgetInstance(context.Background(), "app"); !errors.Is(err, ErrClosed) {
		t.Errorf("ForgetInstance after Close = %v, want ErrClosed", err)
	}
}

// writeVersion1Store creates tokens.sqlite as schema version 1 left it, with
// one token for secret.
func writeVersion1Store(t *testing.T, dir, secret string) {
	t.Helper()
	db, err := sql.Open("sqlite", storeDSN(filepath.Join(dir, storeFileName)))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`CREATE TABLE tokens (
			seq           INTEGER PRIMARY KEY,
			id            TEXT    NOT NULL UNIQUE,
			name          TEXT    NOT NULL,
			token_hash    TEXT    NOT NULL UNIQUE,
			allow_execute INTEGER NOT NULL DEFAULT 0 CHECK (allow_execute IN (0, 1)),
			created_at    TEXT    NOT NULL
		)`,
		`CREATE TABLE settings (key TEXT NOT NULL PRIMARY KEY, value TEXT NOT NULL)`,
		`INSERT INTO tokens (id, name, token_hash, allow_execute, created_at)
		 VALUES ('t1', 'old', '` + digest(secret) + `', 0, '2026-01-01T00:00:00Z')`,
		`INSERT INTO settings (key, value) VALUES ('auth_enabled', '1')`,
		`PRAGMA user_version = 1`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}

func TestVersion1StoreKeepsTokensForAllInstances(t *testing.T) {
	dir := t.TempDir()
	writeVersion1Store(t, dir, "sqlmcp_old")
	manager, err := Open(dir, "", WithInstanceIDs(instanceList("app")))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = manager.Close() })

	for _, instance := range []string{"app", "any"} {
		if err := manager.Authorize("sqlmcp_old", instance, "query"); err != nil {
			t.Errorf("old token on %q = %v, want nil", instance, err)
		}
	}
	records, err := manager.list(context.Background())
	if err != nil || len(records) != 1 || !records[0].AllInstances {
		t.Fatalf("list = %+v, %v; want the old token for all instances", records, err)
	}
	var version int
	if err := manager.store.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("user_version = %d, %v; want %d", version, err, schemaVersion)
	}
	// A scoped token works in the migrated store.
	_, secret := mustCreateScoped(t, manager, "new", false, []string{"app"})
	if err := manager.Authorize(secret, "any", "query"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("scoped token on another instance = %v, want ErrForbidden", err)
	}
}

func TestOpenRefusesANewerStore(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", storeDSN(filepath.Join(dir, storeFileName)))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 99`); err != nil {
		t.Fatalf("set version: %v", err)
	}
	db.Close()
	if manager, err := Open(dir, ""); err == nil {
		manager.Close()
		t.Fatal("Open accepted a store from a newer version")
	}
}

func TestHandlerCreatesAndListsScopedTokens(t *testing.T) {
	manager := openScopedManager(t, "app", "sales")
	srv := httptest.NewServer(manager.Handler())
	defer srv.Close()

	resp, body := apiRequest(t, srv, http.MethodPost, "/api/tokens", map[string]any{"name": "agent", "instances": []string{"sales", "app"}})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d, body %v", resp.StatusCode, body)
	}
	if body["all_instances"] != false || !reflect.DeepEqual(body["instances"], []any{"app", "sales"}) {
		t.Fatalf("created = %v, want all_instances false and app, sales", body)
	}
	resp, body = apiRequest(t, srv, http.MethodPost, "/api/tokens", map[string]any{"name": "all"})
	if resp.StatusCode != http.StatusCreated || body["all_instances"] != true || !reflect.DeepEqual(body["instances"], []any{}) {
		t.Fatalf("create without instances = %d %v, want all_instances true and []", resp.StatusCode, body)
	}

	resp, body = apiRequest(t, srv, http.MethodGet, "/api/tokens", nil)
	listed, _ := body["tokens"].([]any)
	if resp.StatusCode != http.StatusOK || len(listed) != 2 {
		t.Fatalf("list = %d %v", resp.StatusCode, body)
	}
	first, _ := listed[0].(map[string]any)
	second, _ := listed[1].(map[string]any)
	if first["all_instances"] != false || !reflect.DeepEqual(first["instances"], []any{"app", "sales"}) ||
		second["all_instances"] != true || !reflect.DeepEqual(second["instances"], []any{}) {
		t.Fatalf("listed scopes = %v", listed)
	}
}

func TestHandlerRejectsBadInstanceScopes(t *testing.T) {
	manager := openScopedManager(t, "app")
	srv := httptest.NewServer(manager.Handler())
	defer srv.Close()

	for name, instances := range map[string]any{
		"empty list":     []string{},
		"unknown id":     []string{"ghost"},
		"not a list":     "app",
		"not a string":   []any{1},
		"null in a list": []any{nil},
	} {
		resp, body := apiRequest(t, srv, http.MethodPost, "/api/tokens", map[string]any{"name": "agent", "instances": instances})
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d, body %v; want 400", name, resp.StatusCode, body)
		}
	}
	// null means every instance, like leaving the field out.
	resp, body := apiRequest(t, srv, http.MethodPost, "/api/tokens", map[string]any{"name": "agent", "instances": nil})
	if resp.StatusCode != http.StatusCreated || body["all_instances"] != true {
		t.Fatalf("instances null = %d %v, want a token for all instances", resp.StatusCode, body)
	}
}

// Leaving out "instances" grants every instance, so a misspelled field must
// not be ignored: it would turn the one field that limits a token into the
// widest token.
func TestHandlerRejectsUnknownFields(t *testing.T) {
	manager := openScopedManager(t, "app")
	srv := httptest.NewServer(manager.Handler())
	defer srv.Close()

	for field, body := range map[string]string{
		"instance":          `{"name":"agent","instance":["app"]}`,
		"instance_ids":      `{"name":"agent","instance_ids":["app"]}`,
		"allowed_instances": `{"name":"agent","allowed_instances":["app"]}`,
		"allow_executes":    `{"name":"agent","allow_executes":true}`,
	} {
		resp, got := apiRequest(t, srv, http.MethodPost, "/api/tokens", json.RawMessage(body))
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d, body %v; want 400", field, resp.StatusCode, got)
			continue
		}
		message, _ := got["error"].(string)
		if !strings.Contains(message, "unknown field") {
			t.Errorf("%s: error = %q, want it to say the field is unknown", field, message)
		}
	}

	// A field that is spelled right is still read.
	resp, got := apiRequest(t, srv, http.MethodPost, "/api/tokens", json.RawMessage(`{"name":"agent","instances":["app"]}`))
	if resp.StatusCode != http.StatusCreated || got["all_instances"] != false {
		t.Fatalf("known fields = %d %v, want a token limited to app", resp.StatusCode, got)
	}

	resp, got = apiRequest(t, srv, http.MethodGet, "/api/tokens", nil)
	listed, _ := got["tokens"].([]any)
	if resp.StatusCode != http.StatusOK || len(listed) != 1 {
		t.Fatalf("a rejected request created a token: %d %v", resp.StatusCode, got)
	}
}

func TestHandlerClipsLongUnknownFieldNames(t *testing.T) {
	manager := openScopedManager(t, "app")
	srv := httptest.NewServer(manager.Handler())
	defer srv.Close()

	body := `{"name":"agent","` + strings.Repeat("x", 5000) + `":1}`
	resp, got := apiRequest(t, srv, http.MethodPost, "/api/tokens", json.RawMessage(body))
	message, _ := got["error"].(string)
	if resp.StatusCode != http.StatusBadRequest || !strings.HasPrefix(message, "unknown field ") || len(message) > 100 {
		t.Fatalf("long field name = %d %q, want 400 and a short message", resp.StatusCode, message)
	}
}

// openManagerWhoseListing opens a manager whose instance listing calls during
// the first time it runs, so a test can change instances while a token is
// being created.
func openManagerWhoseListing(t *testing.T, ids []string, during func(manager *Manager)) *Manager {
	t.Helper()
	var (
		manager *Manager
		once    sync.Once
		err     error
	)
	manager, err = Open(t.TempDir(), "", WithInstanceIDs(func(context.Context) ([]string, error) {
		once.Do(func() { during(manager) })
		return ids, nil
	}))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	return manager
}

// forgetTwice is what deleting an instance and creating one under the same ID
// does to the tokens: both drop the grants of the ID.
func forgetTwice(t *testing.T, manager *Manager, instance string) {
	t.Helper()
	for range 2 {
		if err := manager.ForgetInstance(context.Background(), instance); err != nil {
			t.Errorf("ForgetInstance(%q): %v", instance, err)
		}
	}
}

func countGrants(t *testing.T, manager *Manager) int {
	t.Helper()
	var rows int
	if err := manager.store.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM token_instances`).Scan(&rows); err != nil {
		t.Fatalf("count grants: %v", err)
	}
	return rows
}

// An instance named by a token is deleted and created again between the check
// that it exists and the insert. The grant would then belong to a different
// instance than the one checked, so nothing is stored.
func TestCreateTokenRefusesAnInstanceReplacedWhileItIsCreated(t *testing.T) {
	ctx := context.Background()
	manager := openManagerWhoseListing(t, []string{"x"}, func(manager *Manager) { forgetTwice(t, manager, "x") })

	if _, _, err := manager.createToken(ctx, "agent", false, []string{"x"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("createToken = %v, want ErrConflict", err)
	}
	records, err := manager.list(ctx)
	if err != nil || len(records) != 0 || countGrants(t, manager) != 0 {
		t.Fatalf("a refused token left %d records and %d grants (%v)", len(records), countGrants(t, manager), err)
	}

	// With the instance as it is now, the same request goes through.
	rec, secret, err := manager.createToken(ctx, "agent", false, []string{"x"})
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if err := manager.Authorize(secret, "x", "query"); err != nil || !reflect.DeepEqual(rec.Instances, []string{"x"}) {
		t.Fatalf("retried token = %+v, %v; want a grant for x", rec, err)
	}
}

// Only the instances a token names matter, and only changes after the creation
// began: an instance replaced earlier is the one the check sees.
func TestCreateTokenIgnoresChangesThatDoNotConcernIt(t *testing.T) {
	ctx := context.Background()
	manager := openManagerWhoseListing(t, []string{"x", "other"}, func(manager *Manager) { forgetTwice(t, manager, "other") })
	forgetTwice(t, manager, "x")

	if _, _, err := manager.createToken(ctx, "agent", false, []string{"x"}); err != nil {
		t.Fatalf("createToken = %v, want success", err)
	}
}

// Holding the token lock while the instances are listed would order it before
// the instance locks, and instance changes take them the other way around.
func TestCreateTokenDoesNotHoldTheTokenLockWhileListingInstances(t *testing.T) {
	manager := openManagerWhoseListing(t, []string{"x"}, func(manager *Manager) {
		if !manager.mu.TryLock() {
			t.Error("the token lock is held while the instances are listed")
			return
		}
		manager.mu.Unlock()
	})
	if _, _, err := manager.createToken(context.Background(), "agent", false, []string{"x"}); err != nil {
		t.Fatalf("createToken: %v", err)
	}
}

func TestHandlerAnswers409WhenAnInstanceChangedWhileCreating(t *testing.T) {
	manager := openManagerWhoseListing(t, []string{"x"}, func(manager *Manager) { forgetTwice(t, manager, "x") })
	srv := httptest.NewServer(manager.Handler())
	defer srv.Close()

	resp, body := apiRequest(t, srv, http.MethodPost, "/api/tokens", map[string]any{"name": "agent", "instances": []string{"x"}})
	message, _ := body["error"].(string)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(message, "try again") {
		t.Fatalf("create = %d %v, want 409 asking to try again", resp.StatusCode, body)
	}
	resp, body = apiRequest(t, srv, http.MethodPost, "/api/tokens", map[string]any{"name": "agent", "instances": []string{"x"}})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("repeated create = %d %v, want 201", resp.StatusCode, body)
	}
}
