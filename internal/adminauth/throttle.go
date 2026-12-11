package adminauth

import (
	"container/list"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	// freeFailures is how many wrong passwords a client may try before it
	// has to wait. Every failure after that locks the client for twice as
	// long as the one before, from lockBase up to lockCap.
	freeFailures = 5
	lockBase     = time.Second
	lockCap      = 5 * time.Minute

	// maxClients bounds what the throttle remembers; the client that failed
	// longest ago is forgotten first.
	maxClients = 1024

	// unknownClient is the key of a request whose address is not an IP, such
	// as one that came over a Unix socket.
	unknownClient = "unknown"
)

// clientKey names the client of a request by the address the connection came
// from. Never a header: X-Forwarded-For is whatever the client writes. An IPv6
// address stands for its /64, the smallest network a provider hands to one
// customer, so one machine cannot dodge the lock with the addresses of its
// own network.
func clientKey(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = strings.Trim(remoteAddr, "[]")
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return unknownClient
	}
	addr = addr.WithZone("").Unmap()
	if addr.Is4() {
		return addr.String()
	}
	return netip.PrefixFrom(addr, 64).Masked().String()
}

// throttle slows down clients that keep sending wrong passwords. It keeps a
// lock per client, not one for the server: a lock everyone shared would let
// anyone who can reach the server keep the owner out.
type throttle struct {
	now   func() time.Time
	limit int

	mu      sync.Mutex
	clients map[string]*list.Element
	order   *list.List // of *client, the most recently failed in front
}

type client struct {
	key      string
	failures int
	until    time.Time // the client may try again at this time
}

func newThrottle(now func() time.Time, limit int) *throttle {
	return &throttle{now: now, limit: limit, clients: make(map[string]*list.Element), order: list.New()}
}

// wait returns how long the client must wait before it may try a password, or
// zero. A request that has to wait is refused without being checked, and
// neither counts as a failure nor extends the lock.
func (t *throttle) wait(key string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	element, ok := t.clients[key]
	if !ok {
		return 0
	}
	return max(element.Value.(*client).until.Sub(t.now()), 0)
}

// fail records a wrong password and returns the lock it starts, or zero. A
// failure that comes while the client is locked, from a request that was
// already on its way when the lock began, changes nothing.
func (t *throttle) fail(key string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	element, ok := t.clients[key]
	if ok {
		t.order.MoveToFront(element)
	} else {
		if t.order.Len() >= t.limit {
			oldest := t.order.Back()
			delete(t.clients, oldest.Value.(*client).key)
			t.order.Remove(oldest)
		}
		element = t.order.PushFront(&client{key: key})
		t.clients[key] = element
	}

	c := element.Value.(*client)
	now := t.now()
	if now.Before(c.until) {
		return 0
	}
	c.failures++
	if c.failures <= freeFailures {
		return 0
	}
	lock := lockFor(c.failures)
	c.until = now.Add(lock)
	return lock
}

// succeed forgets the client's failures.
func (t *throttle) succeed(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if element, ok := t.clients[key]; ok {
		t.order.Remove(element)
		delete(t.clients, key)
	}
}

// size is the number of clients remembered.
func (t *throttle) size() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.order.Len()
}

// lockFor is the lock after the given number of failures, which is more than
// freeFailures.
func lockFor(failures int) time.Duration {
	doublings := failures - freeFailures - 1
	// Past this the lock is at the cap, and a shift would overflow.
	if doublings >= 20 {
		return lockCap
	}
	return min(lockBase<<doublings, lockCap)
}
