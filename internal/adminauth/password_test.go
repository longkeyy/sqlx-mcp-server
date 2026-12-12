package adminauth

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/argon2"
)

// cheap is the work factor of the tests: the smallest argon2 accepts, so that
// hashing hundreds of passwords stays fast, also under the race detector.
var cheap = cost{memory: 8, time: 1, threads: 1}

func TestHashPasswordWritesAPHCString(t *testing.T) {
	phc, err := hashPassword("correct horse battery", defaultCost)
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	if !strings.HasPrefix(phc, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("hash %q does not carry the argon2id parameters", phc)
	}
	fields := strings.Split(phc, "$")
	if len(fields) != 6 {
		t.Fatalf("hash %q has %d fields, want 6", phc, len(fields))
	}
	salt, err := base64.RawStdEncoding.DecodeString(fields[4])
	if err != nil || len(salt) != saltBytes {
		t.Fatalf("salt %q: %d bytes, %v; want %d bytes of raw base64", fields[4], len(salt), err, saltBytes)
	}
	key, err := base64.RawStdEncoding.DecodeString(fields[5])
	if err != nil || len(key) != keyBytes {
		t.Fatalf("key %q: %d bytes, %v; want %d bytes of raw base64", fields[5], len(key), err, keyBytes)
	}
	if strings.Contains(phc, "correct horse") {
		t.Fatal("the hash contains the password")
	}
}

func TestHashPasswordSaltsEveryHash(t *testing.T) {
	first, err := hashPassword("same password", cheap)
	if err != nil {
		t.Fatal(err)
	}
	second, err := hashPassword("same password", cheap)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("two hashes of one password are identical: the salt is not random")
	}
}

func TestVerifyPassword(t *testing.T) {
	phc, err := hashPassword("correct horse battery", cheap)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		password string
		want     bool
	}{
		"the password":     {"correct horse battery", true},
		"another password": {"correct horse batterz", false},
		"a prefix":         {"correct horse", false},
		"a suffix":         {"correct horse battery ", false},
		"other case":       {"Correct horse battery", false},
		"empty":            {"", false},
	} {
		got, err := verifyPassword(phc, tc.password)
		if err != nil {
			t.Fatalf("%s: verifyPassword: %v", name, err)
		}
		if got != tc.want {
			t.Errorf("%s: verifyPassword = %v, want %v", name, got, tc.want)
		}
	}
}

// The parameters come from the file, so a hash made with other work factors
// still verifies: the operator may raise or lower them without locking anyone
// out.
func TestVerifyPasswordUsesTheParametersOfTheHash(t *testing.T) {
	phc, err := hashPassword("pässwörd 密码 12345", cost{memory: 64, time: 2, threads: 3})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(phc, "m=64,t=2,p=3") {
		t.Fatalf("hash %q lacks the parameters it was made with", phc)
	}
	if ok, err := verifyPassword(phc, "pässwörd 密码 12345"); err != nil || !ok {
		t.Fatalf("verifyPassword = %v, %v; want true", ok, err)
	}
}

// Known answer, made with the reference implementation, so that the format and
// the algorithm cannot drift together with the code that writes them.
func TestVerifyPasswordKnownAnswer(t *testing.T) {
	salt := []byte("0123456789abcdef")
	key := argon2.IDKey([]byte("known answer"), salt, 1, 8, 1, keyBytes)
	phc := fmt.Sprintf("$argon2id$v=19$m=8,t=1,p=1$%s$%s",
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
	if ok, err := verifyPassword(phc, "known answer"); err != nil || !ok {
		t.Fatalf("verifyPassword = %v, %v; want true", ok, err)
	}
	if ok, err := verifyPassword(phc, "known answer!"); err != nil || ok {
		t.Fatalf("verifyPassword with another password = %v, %v; want false", ok, err)
	}
}

// A file that holds anything but a well-formed hash within the limits is an
// error, not a mismatch: the caller must not treat it as a wrong password, and
// argon2.IDKey panics on some of these values.
func TestVerifyPasswordRefusesUnusableHashes(t *testing.T) {
	salt := base64.RawStdEncoding.EncodeToString([]byte("0123456789abcdef"))
	key := base64.RawStdEncoding.EncodeToString(make([]byte, 32))
	format := func(params string) string {
		return fmt.Sprintf("$argon2id$v=19$%s$%s$%s", params, salt, key)
	}
	for name, phc := range map[string]string{
		"empty":               "",
		"not a hash":          "sqladmin_0123456789abcdef0123456789abcdef",
		"argon2i":             strings.Replace(format("m=8,t=1,p=1"), "argon2id", "argon2i", 1),
		"argon2d":             strings.Replace(format("m=8,t=1,p=1"), "argon2id", "argon2d", 1),
		"bcrypt":              "$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy",
		"old version":         strings.Replace(format("m=8,t=1,p=1"), "v=19", "v=16", 1),
		"no version":          strings.Replace(format("m=8,t=1,p=1"), "v=19$", "", 1),
		"missing field":       "$argon2id$v=19$m=8,t=1,p=1$" + salt,
		"extra field":         format("m=8,t=1,p=1") + "$extra",
		"zero time":           format("m=8,t=0,p=1"),
		"zero threads":        format("m=8,t=1,p=0"),
		"threads wrap to 0":   format("m=8,t=1,p=256"),
		"too many threads":    format("m=1024,t=1,p=17"),
		"too little memory":   format("m=7,t=1,p=1"),
		"memory below 8p":     format("m=15,t=1,p=2"),
		"too much memory":     format("m=262145,t=1,p=1"),
		"huge memory":         format("m=4294967295,t=1,p=1"),
		"too many passes":     format("m=8,t=11,p=1"),
		"huge passes":         format("m=8,t=4294967295,p=1"),
		"negative":            format("m=-8,t=1,p=1"),
		"parameter order":     format("t=1,m=8,p=1"),
		"missing parameter":   format("m=8,t=1"),
		"unknown parameter":   format("m=8,t=1,p=1,x=1"),
		"padded numbers":      format("m=08,t=1,p=1"),
		"plus sign":           format("m=+8,t=1,p=1"),
		"spaces":              format("m=8, t=1,p=1"),
		"salt is not base64":  fmt.Sprintf("$argon2id$v=19$m=8,t=1,p=1$!!!$%s", key),
		"padded base64":       fmt.Sprintf("$argon2id$v=19$m=8,t=1,p=1$%s=$%s", salt, key),
		"loose base64":        fmt.Sprintf("$argon2id$v=19$m=8,t=1,p=1$%s$%s", strings.TrimSuffix(salt, "g")+"h", key),
		"salt too short":      fmt.Sprintf("$argon2id$v=19$m=8,t=1,p=1$%s$%s", base64.RawStdEncoding.EncodeToString([]byte("short")), key),
		"key too short":       fmt.Sprintf("$argon2id$v=19$m=8,t=1,p=1$%s$%s", salt, base64.RawStdEncoding.EncodeToString(make([]byte, 15))),
		"key too long":        fmt.Sprintf("$argon2id$v=19$m=8,t=1,p=1$%s$%s", salt, base64.RawStdEncoding.EncodeToString(make([]byte, 65))),
		"empty key":           fmt.Sprintf("$argon2id$v=19$m=8,t=1,p=1$%s$", salt),
		"newline inside":      strings.Replace(format("m=8,t=1,p=1"), "$v=19", "\n$v=19", 1),
		"trailing whitespace": format("m=8,t=1,p=1") + " x",
	} {
		t.Run(name, func(t *testing.T) {
			ok, err := verifyPassword(phc, "anything at all")
			if err == nil || ok {
				t.Fatalf("verifyPassword(%q) = %v, %v; want an error", phc, ok, err)
			}
			if !errors.Is(err, errBadHash) {
				t.Fatalf("error %v does not match errBadHash", err)
			}
		})
	}
}

// The limits are inclusive: the cost the parser accepts is the cost it pays.
func TestVerifyPasswordAcceptsTheLimits(t *testing.T) {
	salt := []byte("0123456789abcdef")
	for _, tc := range []struct {
		memory, passes, threads uint32
		keyLen                  uint32
	}{
		{8, 1, 1, 16},
		{16, 1, 2, 64},
		{128, 10, 16, 32},
	} {
		key := argon2.IDKey([]byte("limits"), salt, tc.passes, tc.memory, uint8(tc.threads), tc.keyLen)
		phc := fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", tc.memory, tc.passes, tc.threads,
			base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
		if ok, err := verifyPassword(phc, "limits"); err != nil || !ok {
			t.Errorf("verifyPassword(%+v) = %v, %v; want true", tc, ok, err)
		}
	}
	// The largest memory is checked without paying for it.
	if err := checkCost(maxMemory, 1, 1, keyBytes); err != nil {
		t.Errorf("checkCost(maxMemory) = %v", err)
	}
	if err := checkCost(maxMemory+1, 1, 1, keyBytes); err == nil {
		t.Error("checkCost accepted more than maxMemory")
	}
}

func TestCheckPassword(t *testing.T) {
	for name, tc := range map[string]struct {
		password string
		ok       bool
	}{
		"empty":                      {"", false},
		"nine characters":            {strings.Repeat("a", 9), false},
		"ten characters":             {strings.Repeat("a", 10), true},
		"256 characters":             {strings.Repeat("a", 256), true},
		"257 characters":             {strings.Repeat("a", 257), false},
		"ten multibyte characters":   {strings.Repeat("密", 10), true},
		"nine multibyte characters":  {strings.Repeat("密", 9), false},
		"256 multibyte characters":   {strings.Repeat("密", 256), true},
		"257 multibyte characters":   {strings.Repeat("密", 257), false},
		"spaces count":               {strings.Repeat(" ", 10), true},
		"combining marks count":      {strings.Repeat("e\u0301", 5), true}, // 10 code points, 5 on screen
		"nine code points":           {strings.Repeat("e\u0301", 4) + "e", false},
		"not valid UTF-8":            {"abcdefghij\xff", false},
		"a lone surrogate encoding":  {"abcdefghij\xed\xa0\x80", false},
		"emoji outside the BMP":      {strings.Repeat("🔑", 10), true},
		"surrounding space is kept":  {" " + strings.Repeat("a", 9) + " ", true},
		"newline is an ordinary one": {"abcdefghi\n", true},
	} {
		err := checkPassword(tc.password)
		if (err == nil) != tc.ok {
			t.Errorf("%s: checkPassword = %v, want ok = %v", name, err, tc.ok)
		}
		if err != nil && !errors.Is(err, errBadPassword) {
			t.Errorf("%s: error %v does not match errBadPassword", name, err)
		}
	}
}

// The message is shown to the person choosing the password; it must say what
// the rule is, and never echo the password.
func TestCheckPasswordNamesTheRule(t *testing.T) {
	err := checkPassword("short")
	if err == nil || !strings.Contains(err.Error(), "10") || !strings.Contains(err.Error(), "256") {
		t.Fatalf("checkPassword(short) = %v; want the 10 to 256 characters rule", err)
	}
	if strings.Contains(err.Error(), "short") {
		t.Fatal("the error echoes the password")
	}
}

func TestSlotRunsOneDerivationAndQueuesAFew(t *testing.T) {
	slot := newSlot(2)
	release, err := slot.acquire(context.Background())
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}

	// Two more may wait.
	got := make(chan error, 3)
	var waiting sync.WaitGroup
	for range 2 {
		waiting.Add(1)
		go func() {
			defer waiting.Done()
			r, err := slot.acquire(context.Background())
			if err == nil {
				r()
			}
			got <- err
		}()
	}
	waitForWaiting(t, slot, 2)

	// The next is refused at once: it neither runs nor queues.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := slot.acquire(ctx); !errors.Is(err, errBusy) {
		t.Fatalf("acquire with a full queue = %v; want errBusy", err)
	}

	release()
	waiting.Wait()
	for range 2 {
		if err := <-got; err != nil {
			t.Fatalf("a queued derivation failed: %v", err)
		}
	}
	// Everything is free again.
	release, err = slot.acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire after the queue drained: %v", err)
	}
	release()
}

func TestSlotLetsAWaiterLeave(t *testing.T) {
	slot := newSlot(1)
	release, err := slot.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := slot.acquire(ctx)
		done <- err
	}()
	waitForWaiting(t, slot, 1)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("acquire after cancel = %v; want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a waiter whose request ended is still waiting")
	}
	// Its place in the queue is free again.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	go func() {
		_, err := slot.acquire(ctx2)
		done <- err
	}()
	waitForWaiting(t, slot, 1)
}

func waitForWaiting(t *testing.T, s *slot, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for s.queued() != n {
		if time.Now().After(deadline) {
			t.Fatalf("%d waiting, want %d", s.queued(), n)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestCheckPasswordRefusesTheMCPToken(t *testing.T) {
	// Without a token to compare with, or with another one, only the rules of
	// checkPassword apply.
	for _, mcp := range []string{"", "  ", otherPassword, mcpToken} {
		if err := CheckPassword(goodPassword, mcp); err != nil {
			t.Errorf("CheckPassword(good, %q) = %v", mcp, err)
		}
	}

	// A token of the MCP routes is no password, however it is spelled in the
	// configuration.
	for _, mcp := range []string{mcpToken, "  " + mcpToken + "\n"} {
		err := CheckPassword(mcpToken, mcp)
		if !errors.Is(err, errBadPassword) {
			t.Errorf("CheckPassword(token, %q) = %v, want errBadPassword", mcp, err)
			continue
		}
		if strings.Contains(err.Error(), mcpToken) {
			t.Errorf("the message repeats the token: %v", err)
		}
		if !strings.Contains(err.Error(), "AUTH_TOKEN") {
			t.Errorf("the message does not name AUTH_TOKEN: %v", err)
		}
	}

	// Only the same string is refused: a password that merely contains the
	// token, or has a blank around it, is a different one.
	for _, password := range []string{mcpToken + " ", " " + mcpToken, mcpToken + "x", strings.ToUpper(mcpToken)} {
		if err := CheckPassword(password, mcpToken); err != nil {
			t.Errorf("CheckPassword(%q, token) = %v, want ok", password, err)
		}
	}

	// The rules of checkPassword still apply when there is a token.
	if err := CheckPassword("short", mcpToken); !errors.Is(err, errBadPassword) {
		t.Errorf("CheckPassword(short, token) = %v, want errBadPassword", err)
	}
}

func TestSlotRefusesARequestThatIsOverAlready(t *testing.T) {
	slot := newSlot(1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := slot.acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("acquire with a cancelled context = %v; want context.Canceled", err)
	}
	// It took nothing: the slot is free for the next request.
	release, err := slot.acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire after the refused one: %v", err)
	}
	release()
}
