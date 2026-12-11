package adminauth

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestSessions(clock *fakeClock) *sessionStore {
	return newSessionStore(clock.Now, sessionTTL, maxSessions)
}

func epochOf(s string) epoch { return sha256.Sum256([]byte(s)) }

func TestIssueReturnsARandomToken(t *testing.T) {
	clock := newFakeClock()
	sessions := newTestSessions(clock)
	seen := map[string]bool{}
	for range 50 {
		token, expires := sessions.issue(epochOf("a"))
		if !strings.HasPrefix(token, sessionPrefix) {
			t.Fatalf("token %q lacks the prefix %q", token, sessionPrefix)
		}
		random := strings.TrimPrefix(token, sessionPrefix)
		if raw, err := hex.DecodeString(random); err != nil || len(raw) != sessionBytes {
			t.Fatalf("token %q: %d bytes of hex, %v; want %d", token, len(raw), err, sessionBytes)
		}
		if seen[token] {
			t.Fatalf("token %q was issued twice", token)
		}
		seen[token] = true
		if want := clock.Now().Add(sessionTTL); !expires.Equal(want) {
			t.Fatalf("expires = %v, want %v", expires, want)
		}
	}
}

// Only the digest is kept, so a dump of the process memory is no list of
// working tokens.
func TestSessionsKeepOnlyDigests(t *testing.T) {
	clock := newFakeClock()
	sessions := newTestSessions(clock)
	token, _ := sessions.issue(epochOf("a"))
	sessions.mu.Lock()
	defer sessions.mu.Unlock()
	if _, ok := sessions.byDigest[sha256.Sum256([]byte(token))]; !ok || len(sessions.byDigest) != 1 {
		t.Fatalf("the store is not keyed by the SHA-256 digest of the token: %d entries", len(sessions.byDigest))
	}
}

func TestLookupFindsALiveSession(t *testing.T) {
	clock := newFakeClock()
	sessions := newTestSessions(clock)
	token, _ := sessions.issue(epochOf("a"))
	other, _ := sessions.issue(epochOf("b"))

	if got, ok := sessions.lookup(token); !ok || got != epochOf("a") {
		t.Fatalf("lookup = %x, %v; want the epoch it was issued under", got, ok)
	}
	if got, ok := sessions.lookup(other); !ok || got != epochOf("b") {
		t.Fatalf("lookup of the other session = %x, %v", got, ok)
	}
}

func TestLookupRefusesWhatWasNeverIssued(t *testing.T) {
	clock := newFakeClock()
	sessions := newTestSessions(clock)
	token, _ := sessions.issue(epochOf("a"))
	for name, candidate := range map[string]string{
		"empty":           "",
		"prefix only":     sessionPrefix,
		"random":          sessionPrefix + strings.Repeat("0", 64),
		"truncated":       token[:len(token)-1],
		"extended":        token + "0",
		"other case":      strings.ToUpper(token),
		"without prefix":  strings.TrimPrefix(token, sessionPrefix),
		"padded":          " " + token,
		"another scheme":  "sqladmin_" + strings.TrimPrefix(token, sessionPrefix),
		"a long garbage":  strings.Repeat("x", 1<<16),
		"a static token":  "my-own-admin-token-123456",
		"with a newline":  token + "\n",
		"with a null":     token + "\x00",
		"the digest only": hex.EncodeToString(sessionDigestForTest(token)),
	} {
		if _, ok := sessions.lookup(candidate); ok {
			t.Errorf("lookup accepted %s", name)
		}
	}
}

func sessionDigestForTest(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func TestSessionsExpire(t *testing.T) {
	clock := newFakeClock()
	sessions := newTestSessions(clock)
	token, _ := sessions.issue(epochOf("a"))

	clock.Advance(sessionTTL - time.Nanosecond)
	if _, ok := sessions.lookup(token); !ok {
		t.Fatal("the session expired before its time")
	}
	clock.Advance(time.Nanosecond)
	if _, ok := sessions.lookup(token); ok {
		t.Fatal("the session is still valid at its expiry")
	}
}

// The lifetime is absolute: using a session does not extend it.
func TestUsingASessionDoesNotExtendIt(t *testing.T) {
	clock := newFakeClock()
	sessions := newTestSessions(clock)
	token, _ := sessions.issue(epochOf("a"))
	for range 23 {
		clock.Advance(time.Hour)
		if _, ok := sessions.lookup(token); !ok {
			t.Fatal("the session ended early")
		}
	}
	clock.Advance(time.Hour)
	if _, ok := sessions.lookup(token); ok {
		t.Fatal("a session in use outlived its day")
	}
}

func TestIssueDropsExpiredSessions(t *testing.T) {
	clock := newFakeClock()
	sessions := newTestSessions(clock)
	for range 10 {
		sessions.issue(epochOf("a"))
	}
	clock.Advance(sessionTTL)
	sessions.issue(epochOf("a"))
	if n := sessions.size(); n != 1 {
		t.Fatalf("%d sessions after the old ones expired, want 1", n)
	}
}

func TestIssueEvictsTheOldestSessionBeyondTheLimit(t *testing.T) {
	clock := newFakeClock()
	sessions := newSessionStore(clock.Now, sessionTTL, 3)
	var tokens []string
	for i := range 3 {
		token, _ := sessions.issue(epochOf("a"))
		tokens = append(tokens, token)
		clock.Advance(time.Minute * time.Duration(i+1))
	}
	fourth, _ := sessions.issue(epochOf("a"))
	if sessions.size() != 3 {
		t.Fatalf("%d sessions, want the limit of 3", sessions.size())
	}
	if _, ok := sessions.lookup(tokens[0]); ok {
		t.Error("the oldest session survived the limit")
	}
	for _, token := range append(tokens[1:], fourth) {
		if _, ok := sessions.lookup(token); !ok {
			t.Errorf("a newer session was evicted")
		}
	}
}

// Using a session does not keep it from being the oldest: sessions end by
// age, not by being forgotten.
func TestEvictionGoesByAgeNotByUse(t *testing.T) {
	clock := newFakeClock()
	sessions := newSessionStore(clock.Now, sessionTTL, 2)
	first, _ := sessions.issue(epochOf("a"))
	clock.Advance(time.Minute)
	second, _ := sessions.issue(epochOf("a"))
	if _, ok := sessions.lookup(first); !ok {
		t.Fatal("the first session is gone")
	}
	sessions.issue(epochOf("a"))
	if _, ok := sessions.lookup(first); ok {
		t.Error("a session that was used lately was kept over a newer one")
	}
	if _, ok := sessions.lookup(second); !ok {
		t.Error("the second session was evicted")
	}
}

func TestRevoke(t *testing.T) {
	clock := newFakeClock()
	sessions := newTestSessions(clock)
	first, _ := sessions.issue(epochOf("a"))
	second, _ := sessions.issue(epochOf("a"))

	sessions.revoke(first)
	if _, ok := sessions.lookup(first); ok {
		t.Fatal("a revoked session is still valid")
	}
	if _, ok := sessions.lookup(second); !ok {
		t.Fatal("revoking one session ended another")
	}
	sessions.revoke(first)
	sessions.revoke("")
	sessions.revoke("garbage")
	if sessions.size() != 1 {
		t.Fatalf("%d sessions, want 1", sessions.size())
	}
}

// A session that was revoked leaves its place in the table, so that the next
// sign-in does not end a live one to make room.
func TestRevokeFreesItsPlaceInTheTable(t *testing.T) {
	clock := newFakeClock()
	sessions := newSessionStore(clock.Now, sessionTTL, 2)
	first, _ := sessions.issue(epochOf("a"))
	second, _ := sessions.issue(epochOf("a"))
	sessions.revoke(second)
	third, _ := sessions.issue(epochOf("a"))
	for name, token := range map[string]string{"first": first, "third": third} {
		if _, ok := sessions.lookup(token); !ok {
			t.Errorf("the %s session was ended although there was room", name)
		}
	}
}

func TestRevokeAll(t *testing.T) {
	clock := newFakeClock()
	sessions := newTestSessions(clock)
	var tokens []string
	for range 5 {
		token, _ := sessions.issue(epochOf("a"))
		tokens = append(tokens, token)
	}
	sessions.revokeAll()
	for _, token := range tokens {
		if _, ok := sessions.lookup(token); ok {
			t.Fatal("a session survived revokeAll")
		}
	}
	if sessions.size() != 0 {
		t.Fatalf("%d sessions left", sessions.size())
	}
	// The store still works.
	token, _ := sessions.issue(epochOf("b"))
	if _, ok := sessions.lookup(token); !ok {
		t.Fatal("a session issued after revokeAll is not valid")
	}
}

func TestSessionsHoldUpUnderConcurrentUse(t *testing.T) {
	clock := newFakeClock()
	sessions := newSessionStore(clock.Now, sessionTTL, 20)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for j := range 200 {
				token, _ := sessions.issue(epochOf("a"))
				sessions.lookup(token)
				if j%5 == 0 {
					sessions.revoke(token)
				}
				if j%50 == 0 {
					sessions.revokeAll()
				}
				clock.Advance(time.Second)
			}
		})
	}
	wg.Wait()
	if n := sessions.size(); n > 20 {
		t.Fatalf("%d sessions, more than the limit of 20", n)
	}
}
