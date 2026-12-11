package tokens

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// executeTool is the only tool gated by the allow_execute flag. Every other
	// tool is available to any valid credential; the database account remains
	// the real SQL privilege boundary.
	executeTool = "execute"

	// discoveryTool is the one tool that targets no instance: it lists the
	// instances a credential reaches. It is the name the routing layer gives it.
	discoveryTool = "list_instances"

	maxNameRunes = 128
)

// Manager owns the token store, the administration API and HTTP
// authentication. It is safe for concurrent use; Close waits for in-flight
// operations and makes every later call fail closed with ErrClosed.
type Manager struct {
	mu         sync.RWMutex
	closed     bool
	store      *store
	legacyHash string // SHA-256 of the configured legacy AUTH_TOKEN, if any.
	handler    http.Handler
	// instanceIDs lists the instances that exist; a new token may only be
	// limited to those. Without it no instance exists.
	instanceIDs func(context.Context) ([]string, error)

	// forgetMu orders ForgetInstance against the last step of createToken. It
	// is a leaf lock: nothing else is acquired while it is held, so the
	// instance locks may be held when taking it.
	forgetMu sync.Mutex
	// forgets counts, per instance ID, how often its grants were dropped. A
	// token creation compares the counts from before it checked the instances
	// with the counts at the insert; a change means an instance was deleted or
	// created again in between.
	forgets map[string]uint64
}

// Option configures a Manager.
type Option func(*Manager)

// WithInstanceIDs sets the function that lists the IDs of the instances that
// exist. Creating a token limited to instances checks each one against it.
func WithInstanceIDs(list func(context.Context) ([]string, error)) Option {
	return func(m *Manager) { m.instanceIDs = list }
}

// principal is the authenticated identity behind a credential.
type principal struct {
	allowExecute bool
	scope        Scope
}

// Scope is the set of instances a credential reaches: every instance, or
// only the listed ones.
type Scope struct {
	all       bool
	instances []string // sorted
}

// allInstances is the scope of the legacy token, of anonymous bootstrap access
// and of tokens created without a list of instances.
var allInstances = Scope{all: true}

// Allows reports whether the scope includes the instance with this exact ID.
func (s Scope) Allows(instance string) bool {
	if s.all {
		return true
	}
	_, found := slices.BinarySearch(s.instances, instance)
	return found
}

func scopeOf(rec record) Scope {
	if rec.AllInstances {
		return allInstances
	}
	return Scope{instances: rec.Instances}
}

// validationError marks client input errors that map to HTTP 400.
type validationError struct{ msg string }

func (e *validationError) Error() string { return e.msg }

// Open opens (creating if needed) tokens.sqlite inside dataDir. A non-empty
// legacyToken (the historical AUTH_TOKEN setting) enables authentication
// immediately, reaches every instance and is always allowed to call execute;
// it is never persisted.
func Open(dataDir, legacyToken string, options ...Option) (*Manager, error) {
	st, err := openStore(dataDir)
	if err != nil {
		return nil, err
	}
	m := &Manager{store: st, forgets: make(map[string]uint64)}
	for _, option := range options {
		if option != nil {
			option(m)
		}
	}
	if legacy := strings.TrimSpace(legacyToken); legacy != "" {
		m.legacyHash = digest(legacy)
	}
	m.handler = http.HandlerFunc(m.serveAPI)
	return m, nil
}

// Authorize checks the current validity of token and whether it may call tool
// on instance. Only list_instances names no instance, with ""; it lists what
// the token reaches, so it needs no scope check. Any other call must name an
// instance the token reaches: an empty one is refused rather than taken for
// "any", so a caller that fails to pass an instance cannot widen a limited
// token. It consults the store on every call, so revocations take effect for
// already-established sessions. Instance IDs match exactly. It returns nil, or
// an error wrapping ErrUnauthorized, ErrForbidden, ErrClosed or a storage
// failure (fail closed).
func (m *Manager) Authorize(token, instance, tool string) error {
	ctx, cancel := context.WithTimeout(context.Background(), queryBudget)
	defer cancel()
	p, err := m.authenticate(ctx, token)
	if err != nil {
		return err
	}
	discovery := instance == "" && tool == discoveryTool
	if !discovery && !p.scope.Allows(instance) {
		return fmt.Errorf("%w: token may not use instance %q", ErrForbidden, instance)
	}
	if isExecuteTool(tool) && !p.allowExecute {
		return fmt.Errorf("%w: token may not call %s", ErrForbidden, executeTool)
	}
	return nil
}

// Scope returns the instances token reaches, reading the store once. It fails
// like Authorize for a credential that is not valid now.
func (m *Manager) Scope(token string) (Scope, error) {
	ctx, cancel := context.WithTimeout(context.Background(), queryBudget)
	defer cancel()
	p, err := m.authenticate(ctx, token)
	if err != nil {
		return Scope{}, err
	}
	return p.scope, nil
}

// ForgetInstance removes every grant of the instance with this ID. Call it
// when the instance is deleted, so no token keeps a grant to it, and before
// an instance is created under the ID, so the new one inherits no grant. A
// token that loses its last instance reaches none. A token being created for
// the instance at the same moment is refused with ErrConflict, so it cannot
// slip a grant in after this call.
func (m *Manager) ForgetInstance(ctx context.Context, instance string) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return ErrClosed
	}
	m.forgetMu.Lock()
	defer m.forgetMu.Unlock()
	m.forgets[instance]++
	return m.store.forgetInstance(ctx, instance)
}

// Close releases the store. It is idempotent and returns nil once closed.
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.closed = true
	if err := m.store.close(); err != nil {
		return fmt.Errorf("tokens: close store: %w", err)
	}
	return nil
}

// authenticate resolves a credential to a principal. While no authentication
// was ever configured (no legacy token, no token ever created) every caller is
// treated as the anonymous bootstrap principal, preserving legacy behavior.
func (m *Manager) authenticate(ctx context.Context, token string) (principal, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return principal{}, ErrClosed
	}

	token = strings.TrimSpace(token)
	if token != "" {
		hash := digest(token)
		if m.legacyHash != "" && subtle.ConstantTimeCompare([]byte(hash), []byte(m.legacyHash)) == 1 {
			return principal{allowExecute: true, scope: allInstances}, nil
		}
		rec, found, err := m.store.lookup(ctx, hash)
		if err != nil {
			return principal{}, err
		}
		if found {
			return principal{allowExecute: rec.AllowExecute, scope: scopeOf(rec)}, nil
		}
	}

	required, err := m.authRequiredLocked(ctx)
	if err != nil {
		return principal{}, err
	}
	if !required {
		return principal{allowExecute: true, scope: allInstances}, nil
	}
	if token == "" {
		return principal{}, fmt.Errorf("%w: missing token", ErrUnauthorized)
	}
	return principal{}, fmt.Errorf("%w: invalid or revoked token", ErrUnauthorized)
}

// authRequired reports whether credentials are mandatory. On failure it
// reports true so callers fail closed.
func (m *Manager) authRequired(ctx context.Context) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return true, ErrClosed
	}
	return m.authRequiredLocked(ctx)
}

func (m *Manager) authRequiredLocked(ctx context.Context) (bool, error) {
	if m.legacyHash != "" {
		return true, nil
	}
	required, err := m.store.authRequired(ctx)
	if err != nil {
		return true, err
	}
	return required, nil
}

// createToken stores a new token. instances nil makes it reach every
// instance; otherwise it reaches only those, which must exist. It returns
// ErrConflict, storing nothing, when one of them is deleted or created again
// while the token is being created.
//
// The instances are listed without holding the manager lock: the instance
// store takes its own locks before calling ForgetInstance, so taking them here
// while holding this one would order the two stores both ways.
func (m *Manager) createToken(ctx context.Context, name string, allowExecute bool, instances []string) (record, string, error) {
	name, err := normalizeName(name)
	if err != nil {
		return record{}, "", err
	}
	if m.isClosed() {
		return record{}, "", ErrClosed
	}

	var before []uint64
	if instances != nil {
		if instances, err = normalizeInstanceIDs(instances); err != nil {
			return record{}, "", err
		}
		// Read before the instances are listed: a change after this point is
		// seen at the insert, one before it is part of what the listing shows.
		before = m.forgetCounts(instances)
		if err := m.requireInstances(ctx, instances); err != nil {
			return record{}, "", err
		}
	}

	secret, err := newTokenSecret()
	if err != nil {
		return record{}, "", err
	}
	id, err := newTokenID()
	if err != nil {
		return record{}, "", err
	}
	rec := record{
		ID:           id,
		Name:         name,
		AllowExecute: allowExecute,
		AllInstances: instances == nil,
		Instances:    instances,
		CreatedAt:    time.Now().UTC().Format(time.RFC3339),
	}
	if rec.Instances == nil {
		rec.Instances = []string{}
	}

	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return record{}, "", ErrClosed
	}
	m.forgetMu.Lock()
	defer m.forgetMu.Unlock()
	if instances != nil && !slices.Equal(before, m.forgetCountsLocked(instances)) {
		return record{}, "", ErrConflict
	}
	if err := m.store.create(ctx, rec, digest(secret)); err != nil {
		return record{}, "", err
	}
	return rec, secret, nil
}

func (m *Manager) isClosed() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.closed
}

// forgetCounts returns, for each instance ID, how often its grants were
// dropped so far.
func (m *Manager) forgetCounts(instances []string) []uint64 {
	m.forgetMu.Lock()
	defer m.forgetMu.Unlock()
	return m.forgetCountsLocked(instances)
}

func (m *Manager) forgetCountsLocked(instances []string) []uint64 {
	counts := make([]uint64, len(instances))
	for i, instance := range instances {
		counts[i] = m.forgets[instance]
	}
	return counts
}

func (m *Manager) list(ctx context.Context) ([]record, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return nil, ErrClosed
	}
	return m.store.list(ctx)
}

func (m *Manager) revokeToken(ctx context.Context, id string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return false, ErrClosed
	}
	return m.store.delete(ctx, id)
}

// normalizeInstanceIDs writes instance IDs the way instance IDs are written,
// trimmed and in lower case, and returns them sorted without duplicates. The
// list must not be empty.
func normalizeInstanceIDs(instances []string) ([]string, error) {
	if len(instances) == 0 {
		return nil, &validationError{msg: "instances must name at least one instance; leave it out for every instance"}
	}
	wanted := make([]string, 0, len(instances))
	for _, instance := range instances {
		instance = strings.ToLower(strings.TrimSpace(instance))
		if instance == "" {
			return nil, &validationError{msg: "instances must not contain a blank ID"}
		}
		wanted = append(wanted, instance)
	}
	slices.Sort(wanted)
	return slices.Compact(wanted), nil
}

// requireInstances fails unless every instance exists.
func (m *Manager) requireInstances(ctx context.Context, wanted []string) error {
	var existing []string
	if m.instanceIDs != nil {
		ids, err := m.instanceIDs(ctx)
		if err != nil {
			return fmt.Errorf("tokens: list instances: %w", err)
		}
		existing = ids
	}
	for _, instance := range wanted {
		if !slices.Contains(existing, instance) {
			return &validationError{msg: fmt.Sprintf("unknown instance %q", instance)}
		}
	}
	return nil
}

func isExecuteTool(tool string) bool {
	return strings.EqualFold(strings.TrimSpace(tool), executeTool)
}

func normalizeName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", &validationError{msg: "name is required"}
	}
	if utf8.RuneCountInString(name) > maxNameRunes {
		return "", &validationError{msg: fmt.Sprintf("name must be at most %d characters", maxNameRunes)}
	}
	if !utf8.ValidString(name) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", &validationError{msg: "name must not contain control characters"}
	}
	return name, nil
}

// isValidationError reports whether err should be surfaced as a 400.
func isValidationError(err error) bool {
	var v *validationError
	return errors.As(err, &v)
}
