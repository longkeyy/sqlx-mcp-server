package instances

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// forgetLog records the IDs SetForget is called with, and whether the
// instance resolved at that moment.
type forgetLog struct {
	mu      sync.Mutex
	m       *Manager
	calls   []string
	failing error
}

func (l *forgetLog) forget(ctx context.Context, id string) error {
	_, err := l.m.Resolve(ctx, id)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, fmt.Sprintf("%s resolves=%v", id, err == nil))
	return l.failing
}

func (l *forgetLog) seen() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.calls...)
}

func TestCreateAndDeleteForgetTheInstanceID(t *testing.T) {
	m, _ := openTestManager(t)
	log := &forgetLog{m: m}
	m.SetForget(log.forget)
	dsn := sqliteFixture(t)

	body := fmt.Sprintf(`{"id":"  Alpha ","dsn":%q}`, dsn)
	if rec := request(t, m, http.MethodPost, "/api/instances", body, nil); rec.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}
	// A create that fails, or a delete of nothing, forgets nothing.
	if rec := request(t, m, http.MethodPost, "/api/instances", body, nil); rec.Code != http.StatusConflict {
		t.Fatalf("second create status=%d, want 409", rec.Code)
	}
	if rec := request(t, m, http.MethodDelete, "/api/instances/alpha", "", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := request(t, m, http.MethodDelete, "/api/instances/alpha", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete status=%d, want 404", rec.Code)
	}

	// Forgetting comes before either change is visible: a new instance is
	// never seen with grants left from an old one under its ID, and a deleted
	// one has none left once it is gone.
	want := []string{"alpha resolves=false", "alpha resolves=true"}
	if got := log.seen(); !reflect.DeepEqual(got, want) {
		t.Fatalf("forget calls = %q, want %q", got, want)
	}
}

func TestFailedForgetLeavesTheInstancesAsTheyWere(t *testing.T) {
	m, _ := openTestManager(t)
	log := &forgetLog{m: m}
	m.SetForget(log.forget)
	dsn := sqliteFixture(t)
	if rec := request(t, m, http.MethodPost, "/api/instances", fmt.Sprintf(`{"id":"alpha","dsn":%q}`, dsn), nil); rec.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}

	log.failing = errors.New("token store down")
	rec := request(t, m, http.MethodPost, "/api/instances", fmt.Sprintf(`{"id":"beta","dsn":%q}`, dsn), nil)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "token store down") {
		t.Fatalf("create with failing forget: status=%d body=%s; want 500 without details", rec.Code, rec.Body.String())
	}
	if _, err := m.Resolve(context.Background(), "beta"); err == nil {
		t.Fatal("beta was created although its grants could not be forgotten")
	}
	rec = request(t, m, http.MethodDelete, "/api/instances/alpha", "", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("delete with failing forget: status=%d body=%s; want 500", rec.Code, rec.Body.String())
	}
	if _, err := m.Resolve(context.Background(), "alpha"); err != nil {
		t.Fatalf("alpha was deleted although its grants could not be forgotten: %v", err)
	}
}

func TestWithoutForgetCreateAndDeleteWork(t *testing.T) {
	m, _ := openTestManager(t)
	dsn := sqliteFixture(t)
	if rec := request(t, m, http.MethodPost, "/api/instances", fmt.Sprintf(`{"id":"alpha","dsn":%q}`, dsn), nil); rec.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := request(t, m, http.MethodDelete, "/api/instances/alpha", "", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d body=%s", rec.Code, rec.Body.String())
	}
}
