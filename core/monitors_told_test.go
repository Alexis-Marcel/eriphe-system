package main

import (
	"context"
	"slices"
	"testing"
	"time"
)

const toldURI = "monitor://received"

// toldWait waits until cond holds, or fails.
func toldWait(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// toldCore is pollCore whose monitor server offers resources/subscribe.
func toldCore(t *testing.T) (*core, *fakeMonitor, *time.Time) {
	t.Helper()
	c, mon, now := pollCore(t)
	mon.mu.Lock()
	mon.subscribable = true
	mon.mu.Unlock()
	u := c.pool.get("monitor")
	u.reconnect()
	toldWait(t, "a session that subscribes", u.subscribes)
	waitListed(t, c)
	return c, mon, now
}

// waitListed waits for the monitor server's resources to be listed.
func waitListed(t *testing.T, c *core) {
	t.Helper()
	u := c.pool.get("monitor")
	toldWait(t, "the resources listed", func() bool { return slices.Contains(u.resourceURIs(), toldURI) })
}

// waitSaid waits for core to have heard the server say uri changed.
func waitSaid(t *testing.T, c *core, uri string) {
	t.Helper()
	toldWait(t, "the update heard", func() bool {
		c.told.mu.Lock()
		defer c.told.mu.Unlock()
		return c.told.said[toldKey("monitor", uri)]
	})
}

func mailsSpec() monitorSpec {
	return monitorSpec{Server: "monitor", Resource: toldURI, Every: 5, Cond: condNew, Path: "messages", ID: "id"}
}

func (m *fakeMonitor) receive(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.got = append(m.got, map[string]any{"id": id, "subject": "s-" + id})
}

func (m *fakeMonitor) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func newIDs(t *testing.T, c *core) []string {
	t.Helper()
	var ids []string
	for _, e := range eventsOf(t, c, evMonitorNew) {
		ids = append(ids, valueText(e.Payload["id"]))
	}
	return ids
}

// A resource monitor subscribes to its resource; the server's update makes
// it look before its poll is due, and a burst gives one look, the next one
// once monitorToldEvery is up.
func TestMonitorToldLooksAtOnce(t *testing.T) {
	c, mon, now := toldCore(t)
	if err := c.saveMonitor("mails", mailsSpec()); err != nil {
		t.Fatal(err)
	}
	lookAt(c, *now) // the baseline, and the subscription
	toldWait(t, "subscribed", func() bool { return mon.subscribed(toldURI) })
	mon.receive("m1")
	mon.updated(toldURI)
	waitSaid(t, c, toldURI)
	calls := mon.callCount()
	lookAt(c, now.Add(time.Minute)) // its poll is due at 5 minutes
	if mon.callCount() != calls+1 || !slices.Equal(newIDs(t, c), []string{"m1"}) {
		t.Fatalf("told: %d calls, events %v", mon.callCount()-calls, newIDs(t, c))
	}
	// A burst within monitorToldEvery: one look, when it is up.
	mon.receive("m2")
	for range 3 {
		mon.updated(toldURI)
	}
	waitSaid(t, c, toldURI)
	calls = mon.callCount()
	if wait := c.tickMonitors(context.Background(), now.Add(time.Minute+4*time.Second)); wait != 6*time.Second {
		t.Fatalf("waits %v", wait)
	}
	if mon.callCount() != calls {
		t.Fatal("looked within monitorToldEvery")
	}
	lookAt(c, now.Add(time.Minute+monitorToldEvery))
	lookAt(c, now.Add(time.Minute+monitorToldEvery+time.Second))
	if mon.callCount() != calls+1 || !slices.Equal(newIDs(t, c), []string{"m1", "m2"}) {
		t.Fatalf("burst: %d calls, events %v", mon.callCount()-calls, newIDs(t, c))
	}
	// The poll still looks, at its every after the last look.
	calls = mon.callCount()
	lookAt(c, now.Add(time.Minute+monitorToldEvery+5*time.Minute))
	if mon.callCount() != calls+1 {
		t.Fatal("the poll stopped")
	}
}

// The loop wakes when the server tells: the look comes without a tick.
func TestMonitorToldWakesTheLoop(t *testing.T) {
	c, mon, _ := toldCore(t)
	if err := c.saveMonitor("mails", mailsSpec()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.runMonitors(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	toldWait(t, "subscribed", func() bool { return mon.subscribed(toldURI) })
	toldWait(t, "the baseline", func() bool {
		m, err := c.monitorNamed("mails")
		return err == nil && m.Look.Known
	})
	mon.receive("m1")
	mon.updated(toldURI)
	toldWait(t, "the event", func() bool { return len(eventsOf(t, c, evMonitorNew)) == 1 })
}

// Told while a change waits for its second look, a monitor does not look:
// the second look keeps its half minute.
func TestMonitorToldKeepsTheConfirmation(t *testing.T) {
	c, mon, now := toldCore(t)
	if err := c.saveMonitor("inbox", monitorSpec{Server: "monitor", Resource: toldURI, Every: 5, Path: "messages"}); err != nil {
		t.Fatal(err)
	}
	lookAt(c, *now)
	toldWait(t, "subscribed", func() bool { return mon.subscribed(toldURI) })
	mon.receive("m1")
	mon.updated(toldURI)
	waitSaid(t, c, toldURI)
	lookAt(c, now.Add(time.Minute)) // sees the change, which waits
	mon.updated(toldURI)
	waitSaid(t, c, toldURI)
	calls := mon.callCount()
	lookAt(c, now.Add(time.Minute+15*time.Second))
	if mon.callCount() != calls {
		t.Fatal("told during its confirmation, it looked")
	}
	lookAt(c, now.Add(time.Minute+monitorConfirm))
	if es := eventsOf(t, c, evMonitorChanged); len(es) != 1 {
		t.Fatalf("changed %+v", es)
	}
}

// A server that cannot subscribe is polled, with no error.
func TestMonitorToldWithoutSubscribe(t *testing.T) {
	c, mon, now := pollCore(t)
	waitListed(t, c)
	if err := c.saveMonitor("mails", mailsSpec()); err != nil {
		t.Fatal(err)
	}
	lookAt(c, *now)
	if u := c.pool.get("monitor"); u.subscribes() || mon.subscribed(toldURI) {
		t.Fatal("subscribed to a server that does not offer it")
	}
	mon.receive("m1")
	lookAt(c, now.Add(time.Minute))
	if len(newIDs(t, c)) != 0 {
		t.Fatal("looked before its poll")
	}
	lookAt(c, now.Add(5*time.Minute))
	m, _ := c.monitorNamed("mails")
	if !slices.Equal(newIDs(t, c), []string{"m1"}) || m.Look.Error != "" || m.Look.Waiting != "" {
		t.Fatalf("events %v, look %+v", newIDs(t, c), m.Look)
	}
	if es := eventsOf(t, c, evMonitorFailed); len(es) != 0 {
		t.Fatalf("failed %+v", es)
	}
}

// A server that offers subscriptions but refuses one is polled, with no
// error.
func TestMonitorToldRefused(t *testing.T) {
	c, mon, now := pollCore(t)
	mon.mu.Lock()
	mon.subscribable, mon.refuses = true, true
	mon.mu.Unlock()
	u := c.pool.get("monitor")
	u.reconnect()
	toldWait(t, "a session that subscribes", u.subscribes)
	waitListed(t, c)
	if err := c.saveMonitor("mails", mailsSpec()); err != nil {
		t.Fatal(err)
	}
	lookAt(c, *now)
	toldWait(t, "the subscription refused", func() bool {
		mon.mu.Lock()
		defer mon.mu.Unlock()
		return mon.refused > 0
	})
	mon.receive("m1")
	lookAt(c, now.Add(5*time.Minute))
	m, _ := c.monitorNamed("mails")
	if !slices.Equal(newIDs(t, c), []string{"m1"}) || m.Look.Error != "" || m.Look.Waiting != "" {
		t.Fatalf("events %v, look %+v", newIDs(t, c), m.Look)
	}
	if es := eventsOf(t, c, evMonitorFailed); len(es) != 0 {
		t.Fatalf("failed %+v", es)
	}
}

// Paused, a monitor is unsubscribed and told nothing; resumed, subscribed
// again; deleted, unsubscribed.
func TestMonitorToldPausedRemoved(t *testing.T) {
	c, mon, now := toldCore(t)
	if err := c.saveMonitor("mails", mailsSpec()); err != nil {
		t.Fatal(err)
	}
	lookAt(c, *now)
	toldWait(t, "subscribed", func() bool { return mon.subscribed(toldURI) })
	if err := c.pauseMonitor("mails", true); err != nil {
		t.Fatal(err)
	}
	lookAt(c, now.Add(time.Second))
	toldWait(t, "unsubscribed", func() bool { return !mon.subscribed(toldURI) })
	calls := mon.callCount()
	c.monitorResourceUpdated("monitor", toldURI) // said late
	lookAt(c, now.Add(time.Minute))
	if mon.callCount() != calls {
		t.Fatal("a paused monitor looked")
	}
	if err := c.pauseMonitor("mails", false); err != nil {
		t.Fatal(err)
	}
	lookAt(c, now.Add(2*time.Minute))
	toldWait(t, "subscribed again", func() bool { return mon.subscribed(toldURI) })
	if err := c.deleteMonitor("mails"); err != nil {
		t.Fatal(err)
	}
	lookAt(c, now.Add(3*time.Minute))
	toldWait(t, "unsubscribed once deleted", func() bool { return !mon.subscribed(toldURI) })
	if got := c.pool.get("monitor").following(); len(got) != 0 {
		t.Fatalf("still following %v", got)
	}
}

// A new session is subscribed again, before any tick.
func TestMonitorToldResubscribes(t *testing.T) {
	c, mon, now := toldCore(t)
	if err := c.saveMonitor("mails", mailsSpec()); err != nil {
		t.Fatal(err)
	}
	lookAt(c, *now)
	toldWait(t, "subscribed", func() bool { return mon.subscribed(toldURI) })
	u := c.pool.get("monitor")
	mon.mu.Lock()
	first := mon.srv
	mon.mu.Unlock()
	u.reconnect()
	toldWait(t, "a new session subscribed", func() bool {
		mon.mu.Lock()
		defer mon.mu.Unlock()
		return mon.srv != first && mon.subs[toldURI]
	})
	waitListed(t, c)
	mon.receive("m1")
	mon.updated(toldURI)
	waitSaid(t, c, toldURI)
	lookAt(c, now.Add(time.Minute))
	if !slices.Equal(newIDs(t, c), []string{"m1"}) {
		t.Fatalf("events %v", newIDs(t, c))
	}
}

// A tool monitor subscribes to nothing, and an update makes it look no
// sooner.
func TestMonitorToldNotTools(t *testing.T) {
	c, mon, now := toldCore(t)
	if err := c.saveMonitor("etat", monitorSpec{Server: "monitor", Tool: "status", Args: map[string]any{"service": "web"}, Every: 5, Path: "data.state"}); err != nil {
		t.Fatal(err)
	}
	lookAt(c, *now)
	if got := c.pool.get("monitor").following(); len(got) != 0 || mon.subscribed(toldURI) {
		t.Fatalf("a tool monitor follows %v", got)
	}
	calls := mon.callCount()
	c.monitorResourceUpdated("monitor", toldURI)
	lookAt(c, now.Add(time.Minute))
	if mon.callCount() != calls {
		t.Fatal("a tool monitor looked when told")
	}
}

// Following a resource does not wait on its subscription, which on the
// 2026-07-28 protocol is a stream that lasts as long as it: the monitors'
// loop goes on, and the server's updates still reach it.
func TestMonitorToldFollowReturns(t *testing.T) {
	c, mon, _ := toldCore(t)
	u := c.pool.get("monitor")
	if s, _ := u.live(); s.InitializeResult().ProtocolVersion != "2026-07-28" {
		t.Fatalf("protocol %s: the test means the stream one", s.InitializeResult().ProtocolVersion)
	}
	done := make(chan struct{})
	go func() { u.follow([]string{toldURI}); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("follow waits on its subscription")
	}
	toldWait(t, "subscribed", func() bool { return mon.subscribed(toldURI) })
	mon.updated(toldURI)
	waitSaid(t, c, toldURI)
}
