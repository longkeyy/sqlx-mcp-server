package adminauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// sessionPrefix tells a session token from the other secrets in a log or
	// a bug report, and from the static admin token.
	sessionPrefix = "sqlsess_"
	sessionBytes  = 32

	// sessionTTL is the lifetime of a session, counted from sign-in. Using it
	// does not extend it.
	sessionTTL = 24 * time.Hour

	// maxSessions bounds the table. When it is full the oldest session ends.
	maxSessions = 100

	sessionTokenLength = len(sessionPrefix) + 2*sessionBytes
)

// sessionStore holds the sessions a sign-in started. They live in memory only:
// restarting the server signs everyone out, and nothing about a session
// reaches the disk.
//
// A session is the proof that someone knew the password, valid while the
// password file still has the epoch the session was issued under. The store
// keeps the epoch with each session and leaves the comparison with the
// current one to the caller.
type sessionStore struct {
	now   func() time.Time
	ttl   time.Duration
	limit int

	mu       sync.Mutex
	byDigest map[[sha256.Size]byte]session
	order    [][sha256.Size]byte // by issue time, the oldest first
}

type session struct {
	epoch   epoch
	expires time.Time
}

func newSessionStore(now func() time.Time, ttl time.Duration, limit int) *sessionStore {
	return &sessionStore{now: now, ttl: ttl, limit: limit, byDigest: make(map[[sha256.Size]byte]session)}
}

// issue starts a session under epoch and returns its token and the time it
// ends. Only the SHA-256 digest of the token is kept: the token holds 256
// random bits, so the digest needs no slow hash, and a copy of the table
// holds no working token.
func (s *sessionStore) issue(e epoch) (token string, expires time.Time) {
	random := make([]byte, sessionBytes)
	// Since Go 1.24 Read cannot fail: it ends the program if the system has
	// no randomness.
	_, _ = rand.Read(random)
	token = sessionPrefix + hex.EncodeToString(random)
	digest := sha256.Sum256([]byte(token))

	now := s.now()
	expires = now.Add(s.ttl)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropExpired(now)
	for len(s.order) >= s.limit {
		delete(s.byDigest, s.order[0])
		s.order = s.order[1:]
	}
	s.byDigest[digest] = session{epoch: e, expires: expires}
	s.order = append(s.order, digest)
	return token, expires
}

// dropExpired ends the sessions whose time has come. They all live equally
// long, so they are the oldest ones. The caller holds the lock.
func (s *sessionStore) dropExpired(now time.Time) {
	for len(s.order) > 0 && !now.Before(s.byDigest[s.order[0]].expires) {
		delete(s.byDigest, s.order[0])
		s.order = s.order[1:]
	}
}

// lookup returns the epoch of the live session with this token.
func (s *sessionStore) lookup(token string) (epoch, bool) {
	if !wellFormedSession(token) {
		return epoch{}, false
	}
	digest := sha256.Sum256([]byte(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	found, ok := s.byDigest[digest]
	if !ok || !s.now().Before(found.expires) {
		return epoch{}, false
	}
	return found.epoch, true
}

// wellFormedSession is the cheap test that keeps a long or foreign value from
// being hashed and looked up at all.
func wellFormedSession(token string) bool {
	return len(token) == sessionTokenLength && strings.HasPrefix(token, sessionPrefix)
}

// revoke ends the session with this token, if there is one.
func (s *sessionStore) revoke(token string) {
	if !wellFormedSession(token) {
		return
	}
	digest := sha256.Sum256([]byte(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.byDigest[digest]; !ok {
		return
	}
	delete(s.byDigest, digest)
	if i := slices.Index(s.order, digest); i >= 0 {
		s.order = slices.Delete(s.order, i, i+1)
	}
}

// revokeAll ends every session.
func (s *sessionStore) revokeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.byDigest)
	s.order = nil
}

// size is the number of sessions held, expired ones that no sign-in has swept
// yet included.
func (s *sessionStore) size() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.byDigest)
}
