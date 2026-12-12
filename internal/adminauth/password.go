package adminauth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	// MinPasswordLength and MaxPasswordLength bound a password, counted in
	// Unicode code points. Nothing is trimmed or normalized: what was typed
	// is what is hashed.
	MinPasswordLength = 10
	MaxPasswordLength = 256

	// A new hash gets a salt and a key of these sizes.
	saltBytes = 16
	keyBytes  = 32

	// What a stored hash may ask for. The file is read on every sign-in and
	// may be edited by hand or restored from a backup, so its parameters are
	// bounded: argon2.IDKey panics on a zero count and a hash that asks for
	// gigabytes would let one request take the process down. The lower
	// bounds are the least argon2 accepts.
	minMemoryPerThread = 8
	maxMemory          = 256 * 1024 // KiB
	maxPasses          = 10
	maxThreads         = 16
	minSaltBytes       = 8
	maxSaltBytes       = 64
	minKeyBytes        = 16
	maxKeyBytes        = 64

	// maxQueued is how many sign-ins may wait for the derivation that is
	// running.
	maxQueued = 4
)

// cost is the work factor of a new hash: memory in KiB, passes over it, and
// parallel lanes. A stored hash carries its own, so changing the default
// never locks anyone out.
type cost struct {
	memory  uint32
	time    uint32
	threads uint8
}

// defaultCost follows the RFC 9106 second recommendation (64 MiB, 3 passes,
// 2 lanes): about 100 ms and 64 MiB per hash on current hardware.
var defaultCost = cost{memory: 64 * 1024, time: 3, threads: 2}

// idKey derives a key. It is argon2.IDKey; tests replace it to see where the
// derivations run and how many run at once.
var idKey = argon2.IDKey

var (
	// errBadHash marks a stored hash that is no argon2id hash within the
	// limits. It is a damaged file, not a wrong password.
	errBadHash = errors.New("unusable password hash")

	// errBadPassword marks a password that breaks the rules in checkPassword.
	errBadPassword = errors.New("invalid password")

	// errBusy is returned when too many derivations are waiting.
	errBusy = errors.New("too many password checks in progress")
)

// checkPassword applies the rules for a new password. The messages are shown
// to the person choosing it, so they state the rule and never echo the value.
func checkPassword(password string) error {
	if !utf8.ValidString(password) {
		return fmt.Errorf("%w: it must be valid UTF-8 text", errBadPassword)
	}
	if n := utf8.RuneCountInString(password); n < MinPasswordLength || n > MaxPasswordLength {
		return fmt.Errorf("%w: use %d to %d characters", errBadPassword, MinPasswordLength, MaxPasswordLength)
	}
	return nil
}

// CheckPassword applies the rules for a new admin password: the length and
// encoding checked by checkPassword, and that it is not the access token of the
// MCP routes (mcpToken, which may be blank). Otherwise anyone holding that
// token could sign in to the management UI with it.
//
// The password is compared as typed, the token without the blanks around it,
// the way each is read.
func CheckPassword(password, mcpToken string) error {
	if err := checkPassword(password); err != nil {
		return err
	}
	if password == strings.TrimSpace(mcpToken) {
		return fmt.Errorf("%w: it must differ from AUTH_TOKEN, the access token of the MCP routes", errBadPassword)
	}
	return nil
}

// hashPassword returns the PHC string of password:
//
//	$argon2id$v=19$m=65536,t=3,p=2$<salt>$<key>
//
// with the salt and the key in unpadded standard base64.
func hashPassword(password string, c cost) (string, error) {
	if err := checkCost(c.memory, c.time, uint32(c.threads), keyBytes); err != nil {
		return "", err
	}
	salt := make([]byte, saltBytes)
	// Read fills the salt or ends the program: it has returned no error since
	// Go 1.24.
	_, _ = rand.Read(salt)
	key := idKey([]byte(password), salt, c.time, c.memory, c.threads, keyBytes)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, c.memory, c.time, c.threads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

// verifyPassword reports whether password is the one phc was made from. The
// error is non-nil, and matches errBadHash, when phc cannot be checked at all.
// The comparison takes the same time whatever the password.
func verifyPassword(phc, password string) (bool, error) {
	h, err := parseHash(phc)
	if err != nil {
		return false, err
	}
	key := idKey([]byte(password), h.salt, h.time, h.memory, h.threads, uint32(len(h.key)))
	return subtle.ConstantTimeCompare(key, h.key) == 1, nil
}

type parsedHash struct {
	memory  uint32
	time    uint32
	threads uint8
	salt    []byte
	key     []byte
}

// parseHash reads the one form hashPassword writes, strictly: a different
// spelling of the same hash is as suspect as a different algorithm. The
// errors never quote the input.
func parseHash(phc string) (parsedHash, error) {
	bad := func(reason string) (parsedHash, error) {
		return parsedHash{}, fmt.Errorf("%w: %s", errBadHash, reason)
	}
	if strings.ContainsAny(phc, " \t\r\n") {
		return bad("it contains whitespace")
	}
	// "$argon2id$v=19$m=..,t=..,p=..$salt$key" splits into six fields, the
	// first of them empty.
	fields := strings.Split(phc, "$")
	if len(fields) != 6 || fields[0] != "" {
		return bad("it is not a PHC string")
	}
	if fields[1] != "argon2id" {
		return bad("the algorithm is not argon2id")
	}
	if fields[2] != "v="+strconv.Itoa(argon2.Version) {
		return bad("the argon2 version is not 19")
	}

	params := strings.Split(fields[3], ",")
	if len(params) != 3 {
		return bad("the parameters are not m, t and p")
	}
	memory, okM := number(params[0], "m=")
	passes, okT := number(params[1], "t=")
	threads, okP := number(params[2], "p=")
	if !okM || !okT || !okP {
		return bad("the parameters are not m, t and p")
	}

	salt, errSalt := base64.RawStdEncoding.Strict().DecodeString(fields[4])
	key, errKey := base64.RawStdEncoding.Strict().DecodeString(fields[5])
	if errSalt != nil || errKey != nil {
		return bad("the salt or the key is not base64")
	}
	if len(salt) < minSaltBytes || len(salt) > maxSaltBytes {
		return bad("the salt has an unsupported length")
	}
	if err := checkCost(memory, passes, threads, len(key)); err != nil {
		return parsedHash{}, err
	}
	return parsedHash{memory: memory, time: passes, threads: uint8(threads), salt: salt, key: key}, nil
}

// checkCost applies the limits above. threads is wider than the uint8 of
// argon2 so that 256 is refused instead of becoming 0.
func checkCost(memory, passes, threads uint32, keyLen int) error {
	switch {
	case passes < 1 || passes > maxPasses:
		return fmt.Errorf("%w: the number of passes is out of range", errBadHash)
	case threads < 1 || threads > maxThreads:
		return fmt.Errorf("%w: the number of threads is out of range", errBadHash)
	case memory < minMemoryPerThread*threads || memory > maxMemory:
		return fmt.Errorf("%w: the memory is out of range", errBadHash)
	case keyLen < minKeyBytes || keyLen > maxKeyBytes:
		return fmt.Errorf("%w: the key has an unsupported length", errBadHash)
	}
	return nil
}

// number parses "<prefix><decimal>" in the canonical spelling: no sign, no
// leading zeros, nothing after the digits.
func number(part, prefix string) (uint32, bool) {
	digits, ok := strings.CutPrefix(part, prefix)
	if !ok || digits == "" {
		return 0, false
	}
	n, err := strconv.ParseUint(digits, 10, 32)
	if err != nil || strconv.FormatUint(n, 10) != digits {
		return 0, false
	}
	return uint32(n), true
}

// slot lets one key derivation run at a time and a few more wait. Each run
// holds about 64 MiB while the sign-in routes need no credentials, so without
// a bound a burst of requests would hold gigabytes at once; with it, the rest
// are refused at once. A Guard owns one, and a process has one Guard.
type slot struct {
	running chan struct{}

	mu      sync.Mutex
	waiting int
	max     int
}

func newSlot(maxWaiting int) *slot {
	return &slot{running: make(chan struct{}, 1), max: maxWaiting}
}

// acquire waits for the slot and returns the function that frees it. It
// returns errBusy when the queue is full, and the error of ctx when the
// request ends first.
func (s *slot) acquire(ctx context.Context) (release func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case s.running <- struct{}{}:
		return s.releaser(), nil
	default:
	}

	s.mu.Lock()
	if s.waiting >= s.max {
		s.mu.Unlock()
		return nil, errBusy
	}
	s.waiting++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.waiting--
		s.mu.Unlock()
	}()

	select {
	case s.running <- struct{}{}:
		return s.releaser(), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *slot) releaser() func() {
	var once sync.Once
	return func() { once.Do(func() { <-s.running }) }
}

// queued is the number of callers waiting for the slot.
func (s *slot) queued() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.waiting
}
