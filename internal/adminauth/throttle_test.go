package adminauth

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// fakeClock is a clock the tests move by hand.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// In makes the clock report its time in loc. The instant is the same.
func (c *fakeClock) In(loc *time.Location) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.In(loc)
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newTestThrottle(clock *fakeClock) *throttle {
	return newThrottle(clock.Now, maxClients)
}

func TestClientKey(t *testing.T) {
	for name, tc := range map[string]struct{ remote, want string }{
		"ipv4 and port":              {"192.0.2.1:5678", "192.0.2.1"},
		"ipv4 other port":            {"192.0.2.1:80", "192.0.2.1"},
		"ipv4 without a port":        {"192.0.2.1", "192.0.2.1"},
		"loopback":                   {"127.0.0.1:1", "127.0.0.1"},
		"ipv6 and port":              {"[2001:db8:1:2:3:4:5:6]:80", "2001:db8:1:2::/64"},
		"ipv6 in the same /64":       {"[2001:db8:1:2:ffff:ffff:ffff:ffff]:9", "2001:db8:1:2::/64"},
		"ipv6 in the next /64":       {"[2001:db8:1:3::1]:80", "2001:db8:1:3::/64"},
		"ipv6 without a port":        {"2001:db8:1:2::1", "2001:db8:1:2::/64"},
		"ipv4-mapped ipv6":           {"[::ffff:192.0.2.1]:80", "192.0.2.1"},
		"ipv6 with a zone":           {"[fe80::1%eth0]:80", "fe80::/64"},
		"ipv6 loopback":              {"[::1]:80", "::/64"},
		"empty":                      {"", "unknown"},
		"unix socket":                {"@", "unknown"},
		"a name":                     {"example.com:80", "unknown"},
		"a port only":                {":80", "unknown"},
		"not an address":             {"not an address", "unknown"},
		"ipv4 with a leading space":  {" 192.0.2.1:80", "unknown"},
		"ipv4 with a trailing colon": {"192.0.2.1:", "192.0.2.1"},
	} {
		if got := clientKey(tc.remote); got != tc.want {
			t.Errorf("%s: clientKey(%q) = %q, want %q", name, tc.remote, got, tc.want)
		}
	}
}

func TestThrottleLetsAClientTryFiveTimesFreely(t *testing.T) {
	clock := newFakeClock()
	th := newTestThrottle(clock)
	if d := th.wait("a"); d != 0 {
		t.Fatalf("a client that never failed must wait %v", d)
	}
	for i := 1; i <= freeFailures; i++ {
		th.fail("a")
		if d := th.wait("a"); d != 0 {
			t.Fatalf("after %d failures the client must wait %v; the first %d are free", i, d, freeFailures)
		}
	}
}

func TestThrottleLocksAndDoublesToACap(t *testing.T) {
	clock := newFakeClock()
	th := newTestThrottle(clock)
	for range freeFailures {
		th.fail("a")
	}
	want := []time.Duration{
		1 * time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
		32 * time.Second, 64 * time.Second, 128 * time.Second, 256 * time.Second,
		5 * time.Minute, 5 * time.Minute, 5 * time.Minute,
	}
	for i, lock := range want {
		th.fail("a")
		if d := th.wait("a"); d != lock {
			t.Fatalf("failure %d: the lock is %v, want %v", freeFailures+1+i, d, lock)
		}
		// A client that waits it out may try again.
		clock.Advance(lock - time.Nanosecond)
		if d := th.wait("a"); d != time.Nanosecond {
			t.Fatalf("failure %d: %v left of the lock, want 1ns", freeFailures+1+i, d)
		}
		clock.Advance(time.Nanosecond)
		if d := th.wait("a"); d != 0 {
			t.Fatalf("failure %d: the lock is still %v after it ran out", freeFailures+1+i, d)
		}
	}
}

// fail says how long the failure it recorded locks the client, so the server
// can log the moment a lock begins.
func TestThrottleFailReportsTheLockItStarts(t *testing.T) {
	clock := newFakeClock()
	th := newTestThrottle(clock)
	for i := 1; i <= freeFailures; i++ {
		if lock := th.fail("a"); lock != 0 {
			t.Fatalf("failure %d locks for %v; the first %d are free", i, lock, freeFailures)
		}
	}
	if lock := th.fail("a"); lock != time.Second {
		t.Fatalf("the sixth failure locks for %v, want 1s", lock)
	}
	if lock := th.fail("a"); lock != 0 {
		t.Fatalf("a failure during the lock reports a lock of %v", lock)
	}
	clock.Advance(time.Second)
	if lock := th.fail("a"); lock != 2*time.Second {
		t.Fatalf("the next failure locks for %v, want 2s", lock)
	}
}

// A client that never gets it right is held at the cap however long it goes
// on; the doubling must not overflow into a lock that has already run out.
func TestThrottleStaysAtTheCapForever(t *testing.T) {
	clock := newFakeClock()
	th := newTestThrottle(clock)
	for i := 1; i <= 200; i++ {
		th.fail("a")
		if i > freeFailures+9 {
			if d := th.wait("a"); d != lockCap {
				t.Fatalf("failure %d: the lock is %v, want the cap %v", i, d, lockCap)
			}
		}
		clock.Advance(lockCap)
	}
}

// A request that arrives while the client is locked is refused without a
// check, so it counts for nothing. Otherwise a client that keeps knocking
// would push its own lock, and the owner's behind the same address, to the cap.
func TestThrottleIgnoresFailuresDuringALock(t *testing.T) {
	clock := newFakeClock()
	th := newTestThrottle(clock)
	for range freeFailures + 1 {
		th.fail("a")
	}
	if d := th.wait("a"); d != time.Second {
		t.Fatalf("the lock is %v, want 1s", d)
	}
	for range 50 {
		th.fail("a")
	}
	if d := th.wait("a"); d != time.Second {
		t.Fatalf("failures during the lock changed it to %v", d)
	}
	clock.Advance(time.Second)
	th.fail("a")
	if d := th.wait("a"); d != 2*time.Second {
		t.Fatalf("the next lock is %v, want 2s: the failures during the lock were counted", d)
	}
}

func TestThrottleForgetsAClientThatSignsIn(t *testing.T) {
	clock := newFakeClock()
	th := newTestThrottle(clock)
	for range freeFailures + 3 {
		th.fail("a")
	}
	if th.wait("a") == 0 {
		t.Fatal("the client is not locked")
	}
	th.succeed("a")
	if d := th.wait("a"); d != 0 {
		t.Fatalf("a client that signed in must wait %v", d)
	}
	for range freeFailures {
		th.fail("a")
	}
	if d := th.wait("a"); d != 0 {
		t.Fatalf("after a success the five free failures are back, but the client must wait %v", d)
	}
}

// One address cannot lock out another: otherwise anyone who can reach the
// server could keep the owner from signing in.
func TestThrottleKeepsClientsApart(t *testing.T) {
	clock := newFakeClock()
	th := newTestThrottle(clock)
	for range freeFailures + 4 {
		th.fail("attacker")
	}
	if th.wait("attacker") == 0 {
		t.Fatal("the attacker is not locked")
	}
	if d := th.wait("owner"); d != 0 {
		t.Fatalf("another client must wait %v", d)
	}
	th.fail("owner")
	if d := th.wait("owner"); d != 0 {
		t.Fatalf("one failure of another client locked it for %v", d)
	}
}

func TestThrottleKeepsABoundedNumberOfClients(t *testing.T) {
	clock := newFakeClock()
	th := newThrottle(clock.Now, 3)
	lock := func(key string) {
		for range freeFailures + 1 {
			th.fail(key)
		}
	}
	lock("a")
	lock("b")
	lock("c")
	// "a" knocks again while locked, so it is the most recently used and "b"
	// the least.
	clock.Advance(500 * time.Millisecond)
	th.fail("a")
	lock("d")
	if th.size() != 3 {
		t.Fatalf("the throttle remembers %d clients, want 3", th.size())
	}
	if d := th.wait("b"); d != 0 {
		t.Errorf("the least recently used client was kept: it must wait %v", d)
	}
	for _, key := range []string{"a", "c", "d"} {
		if th.wait(key) == 0 {
			t.Errorf("client %q was forgotten", key)
		}
	}
}

func TestThrottleHoldsUpUnderManyClients(t *testing.T) {
	clock := newFakeClock()
	th := newTestThrottle(clock)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 500 {
				key := fmt.Sprintf("client-%d", (i*500+j)%3000)
				th.wait(key)
				th.fail(key)
				if j%7 == 0 {
					th.succeed(key)
				}
			}
		})
	}
	wg.Wait()
	if n := th.size(); n > maxClients {
		t.Fatalf("the throttle remembers %d clients, more than %d", n, maxClients)
	}
}
