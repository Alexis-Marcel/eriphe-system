package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// startServed starts a server as main does (its resources before the
// cache, so that the cache feeds them) and waits for its cache to be warm.
func startServed(t *testing.T, e *testEnv) *cachedEnv {
	t.Helper()
	m, err := NewMailer(e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	ce := &cachedEnv{testEnv: e, m: m, changes: make(chan MailboxChange, 100)}
	m.OnChange = func(c MailboxChange) { ce.changes <- c }
	server := newServer(m, "test")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	m.StartCache(ctx, testCacheOptions())
	for _, a := range m.accounts {
		select {
		case <-a.cache.ready:
		case <-time.After(10 * time.Second):
			t.Fatal("cache not warm")
		}
	}
	for len(ce.changes) > 0 {
		<-ce.changes // the first sync
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	if ce.cs, err = mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ce.cs.Close() })
	return ce
}

// readAt reads mail://events, after a position when one is given.
func readAt(t *testing.T, cs *mcp.ClientSession, after string) ([]mailEvent, string) {
	t.Helper()
	uri := eventsURI
	if after != "" {
		uri += "?after=" + after
	}
	res, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		t.Fatalf("read %s: %v", uri, err)
	}
	var doc struct {
		Events   []mailEvent `json:"events"`
		Position string      `json:"position"`
	}
	if err := json.Unmarshal([]byte(res.Contents[0].Text), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Events, doc.Position
}

func subjectsOf(events []mailEvent) string {
	var out []string
	for _, e := range events {
		out = append(out, e.Kind+":"+e.Subject)
	}
	return strings.Join(out, ",")
}

// A message that lands while the server is stopped is in no log: the
// first sync of the next server tells nothing. Read after the position the
// last server gave, it is there, once.
func TestEventsAfterARestart(t *testing.T) {
	e := newEnv(t, rev2)
	first := startServed(t, e)
	events, pos := readAt(t, first.cs, "")
	if len(events) != 0 || pos == "" {
		t.Fatalf("first read: %+v, position %q", events, pos)
	}
	if p, err := parsePosition(pos); err != nil || len(p.A) != 2 {
		t.Fatalf("position %q: %+v %v", pos, p, err)
	}

	// The server stops; a message lands; another server starts.
	deliver(t, e.alice, "INBOX", samMail)
	next := startServed(t, e)
	if events, _ := readAt(t, next.cs, ""); len(events) != 0 {
		t.Fatalf("the log of the new server: %+v", events)
	}
	events, pos = readAt(t, next.cs, pos)
	if subjectsOf(events) != "added:Lunch" || events[0].Account != "perso" || events[0].ID != "added:"+events[0].Message ||
		events[0].Snippet == "" {
		t.Fatalf("after the restart: %+v", events)
	}

	// Read again from there: nothing twice; the next arrival only.
	if events, _ := readAt(t, next.cs, pos); len(events) != 0 {
		t.Fatalf("read again: %+v", events)
	}
	deliver(t, e.alice, "INBOX", strings.Replace(samMail, "Lunch", "Dinner", 1))
	next.change(t, "perso", "INBOX")
	if events, _ = readAt(t, next.cs, pos); subjectsOf(events) != "added:Dinner" {
		t.Fatalf("the next arrival: %+v", events)
	}

	// Departures seen live come with the arrivals: Dinner, moved out, is
	// no arrival any more.
	onServer(t, e, func(c *imapclient.Client) {
		if _, err := c.Move(uidsFrom(c, "sam"), "Archive").Wait(); err != nil {
			t.Error(err)
		}
	})
	waitFor(t, "the move", func() bool {
		events, _ = readAt(t, next.cs, pos)
		return strings.Contains(subjectsOf(events), "gone:")
	})
	if got := subjectsOf(events); got != "gone:Lunch,gone:Dinner" {
		t.Fatalf("with a departure: %s", got)
	}

	if _, err := next.cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: eventsURI + "?after=nonsense"}); err == nil {
		t.Error("a bad position is read")
	}
}

// An account whose INBOX was renumbered gives its last 7 days once; one
// whose place is not held what arrived after the position was taken.
func TestEventsAfterRenumbered(t *testing.T) {
	e := newEnv(t, rev2)
	deliverAt(t, e.alice, "INBOX", strings.Replace(samMail, "Lunch", "Three days", 1), time.Now().AddDate(0, 0, -3))
	deliverAt(t, e.alice, "INBOX", strings.Replace(samMail, "Lunch", "Ten days", 1), time.Now().AddDate(0, 0, -10))
	ce := startServed(t, e)
	_, pos := readAt(t, ce.cs, "")
	p, _ := parsePosition(pos)
	perso := p.A["perso"]
	perso.V++
	p.A["perso"] = perso
	events, next := readAt(t, ce.cs, p.String())
	// In each account, in the order they arrived in the folder.
	if got := subjectsOf(events); got != "added:Devis cuisine,added:Promo,added:Three days" {
		t.Fatalf("renumbered: %s", got)
	}
	if events, _ := readAt(t, ce.cs, next); len(events) != 0 {
		t.Fatalf("once only: %+v", events)
	}

	// An account the position does not hold (added since): what arrived
	// after the position was taken, not its older mail.
	later := time.Now().Add(time.Hour)
	perso.V--
	perso.T = later.Unix()
	p.A["perso"] = perso
	delete(p.A, "pro")
	deliverAt(t, e.bob, "INBOX", strings.Replace(samMail, "Lunch", "Later", 1), later.Add(time.Minute))
	ce.change(t, "pro", "INBOX")
	if events, _ := readAt(t, ce.cs, p.String()); subjectsOf(events) != "added:Later" || events[0].Account != "pro" {
		t.Fatalf("a place not held: %+v", events)
	}
}

// When the arrivals are more than a read gives, the next read goes on
// from the last one given: none is lost, none comes twice.
func TestEventsAfterCut(t *testing.T) {
	e := newEnv(t, rev2)
	ce := startServed(t, e)
	now := time.Now()
	p := ce.m.here(now)
	for name, at := range p.A {
		at.U = 0
		p.A[name] = at
	}
	seen := map[string]bool{}
	for range 5 {
		events, next := ce.m.arrivalsAfter(p, now, 2)
		if len(events) > 2 {
			t.Fatalf("%d events for 2", len(events))
		}
		for _, ev := range events {
			if seen[ev.ID] {
				t.Fatalf("%s twice", ev.Subject)
			}
			seen[ev.ID] = true
		}
		p = next
	}
	if len(seen) != 3 { // perso's two, pro's one
		t.Fatalf("%d arrivals in all, want 3", len(seen))
	}
}

// An account not warm keeps its place: nothing is skipped.
func TestEventsAfterNotWarm(t *testing.T) {
	e := newEnv(t, rev2)
	m, err := NewMailer(e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := position{A: map[string]inboxPos{"perso": {V: 7, U: 3, T: 100}}}
	events, next := m.arrivalsAfter(p, time.Now(), eventsKept)
	if len(events) != 0 || next.A["perso"] != p.A["perso"] || len(next.A) != 1 {
		t.Fatalf("no cache: %+v %+v", events, next)
	}
}
