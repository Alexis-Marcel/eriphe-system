package main

import (
	"sync"
	"time"
)

// A monitor that reads a resource is also told when it changed, when its
// server can tell: eriphe-core subscribes to the resource
// (resources/subscribe, pool_follow.go) while the monitor is on, and when
// the server says it was updated (notifications/resources/updated), the
// monitor looks at once instead of at its next poll. The look is the same
// (lookMonitor): only when it happens changes. The poll stays, at its
// every, for what a lost notification (a reconnection) would miss.
//
// Only the monitors' loop looks, so two looks never write the same
// monitor's state at once: the pool's hook only notes what the server said
// and wakes the loop. Bursts coalesce: the updates noted between two passes
// give one look, and a monitor is looked at, told, once per
// monitorToldEvery at most; told again within it, it looks when the time
// is up. Told while a change waits for its second look, it does not look:
// that look, half a minute after the first, reads the latest anyway.
// Tool monitors are not told: a tool cannot push.

// monitorToldEvery is the least time between two looks of a monitor that
// its server told; a var for the tests.
var monitorToldEvery = 10 * time.Second

// monitorsTold is what the servers said, kept for the monitors' loop.
type monitorsTold struct {
	mu   sync.Mutex
	said map[string]bool     // server and URI said updated, since the loop's last pass
	wait map[int64]bool      // monitors told, whose look waits for monitorToldEvery
	last map[int64]time.Time // a monitor's last look told by its server
	wake chan struct{}       // pinged when a server says something
}

func toldKey(server, uri string) string { return server + " " + uri }

// wakeup is the channel that wakes the monitors' loop.
func (t *monitorsTold) wakeup() chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.wake == nil {
		t.wake = make(chan struct{}, 1)
	}
	return t.wake
}

// monitorResourceUpdated is the pool's hook: a server said a resource
// changed. It returns at once.
func (c *core) monitorResourceUpdated(server, uri string) {
	t := &c.told
	t.mu.Lock()
	if t.said == nil {
		t.said = map[string]bool{}
	}
	t.said[toldKey(server, uri)] = true
	t.mu.Unlock()
	select {
	case t.wakeup() <- struct{}{}:
	default:
	}
}

// take takes what the servers said since the last pass: the
// monitors on that read one of those resources now wait for a look. It
// forgets the monitors gone.
func (t *monitorsTold) take(ms []*monitor) {
	t.mu.Lock()
	defer t.mu.Unlock()
	said := t.said
	t.said = nil
	if t.wait == nil {
		t.wait, t.last = map[int64]bool{}, map[int64]time.Time{}
	}
	here := map[int64]bool{}
	for _, m := range ms {
		here[m.ID] = true
		if !toldable(m) {
			delete(t.wait, m.ID)
			continue
		}
		if said[toldKey(m.Spec.Server, m.Spec.Resource)] {
			t.wait[m.ID] = true
		}
	}
	for id := range t.last {
		if !here[id] {
			delete(t.last, id)
		}
	}
	for id := range t.wait {
		if !here[id] {
			delete(t.wait, id)
		}
	}
}

// toldable tells a monitor its server may tell: on, and reading a resource.
func toldable(m *monitor) bool {
	return m.State == monitorOn && m.Spec.Way == wayPoll && m.Spec.Resource != ""
}

// due tells whether a told monitor looks now, and else how long until it
// may (0 when it does not wait).
func (t *monitorsTold) due(m *monitor, now time.Time) (bool, time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.wait[m.ID] {
		return false, 0
	}
	if m.Look.Pending {
		delete(t.wait, m.ID) // its second look comes within half a minute
		return false, 0
	}
	if left := t.last[m.ID].Add(monitorToldEvery).Sub(now); left > 0 {
		return false, left
	}
	return true, 0
}

// looked notes a monitor's look: told, it starts its monitorToldEvery.
func (t *monitorsTold) looked(id int64, told bool, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.wait, id) // whatever made it look read the latest
	if told {
		t.last[id] = now
	}
}

// followMonitorResources asks each catalog server for the updates of the
// resources its monitors on read, and for none of the others.
func (c *core) followMonitorResources(ms []*monitor) {
	if c.pool == nil {
		return
	}
	want := map[string][]string{}
	for _, name := range c.catalogNames() {
		want[name] = nil
	}
	for _, m := range ms {
		if _, ok := want[m.Spec.Server]; ok && toldable(m) {
			want[m.Spec.Server] = append(want[m.Spec.Server], m.Spec.Resource)
		}
	}
	for name, uris := range want {
		if u := c.pool.get(name); u != nil {
			u.follow(uris)
		}
	}
}
