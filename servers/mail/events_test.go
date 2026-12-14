package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func readEvents(t *testing.T, cs *mcp.ClientSession) []mailEvent {
	t.Helper()
	res, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: eventsURI})
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Events []mailEvent `json:"events"`
	}
	if err := json.Unmarshal([]byte(res.Contents[0].Text), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Events
}

// uidsFrom finds the UIDs of the selected folder's messages from a sender.
func uidsFrom(c *imapclient.Client, from string) imap.UIDSet {
	res, _ := c.UIDSearch(&imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: "From", Value: from}}}, nil).Wait()
	return imap.UIDSetNum(res.AllUIDs()...)
}

// A message that lands in the INBOX after the first sync is an added
// event, one deleted or moved out by another mail app a gone event, with
// its header; a flag change is none. Subscribers hear each added event.
func TestMailEvents(t *testing.T) {
	e := newEnv(t, rev2)
	m, err := NewMailer(e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	changes := make(chan MailboxChange, 100)
	m.OnChange = func(c MailboxChange) { changes <- c }
	server := newServer(m, "test") // before the cache, as main does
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
	ce := &cachedEnv{testEnv: e, m: m, changes: changes}
	for len(changes) > 0 {
		<-changes // the first sync
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	var mu sync.Mutex
	heard := 0
	notified := func() int { mu.Lock(); defer mu.Unlock(); return heard }
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, &mcp.ClientOptions{
		ResourceUpdatedHandler: func(_ context.Context, r *mcp.ResourceUpdatedNotificationRequest) {
			if r.Params.URI == eventsURI {
				mu.Lock()
				heard++
				mu.Unlock()
			}
		},
	}).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	if err := cs.Subscribe(ctx, &mcp.SubscribeParams{URI: eventsURI}); err != nil {
		t.Fatal(err)
	}

	if got := readEvents(t, cs); len(got) != 0 {
		t.Fatalf("at the first sync: %+v", got)
	}
	deliver(t, e.alice, "INBOX", samMail)
	var got []mailEvent
	waitFor(t, "the arrival", func() bool { got = readEvents(t, cs); return len(got) == 1 })
	in := got[0]
	if in.Kind != "added" || in.ID != "added:"+in.Message || in.Message == "" || in.Account != "perso" ||
		in.Subject != "Lunch" || !strings.Contains(in.From, "sam@example.org") || in.Date == "" || in.Snippet == "" {
		t.Fatalf("arrival %+v", in)
	}
	waitFor(t, "the arrival's notification", func() bool { return notified() == 1 })
	ce.change(t, "perso", "INBOX") // the arrival's

	// Read elsewhere: no event.
	onServer(t, e, func(c *imapclient.Client) {
		c.Store(uidsFrom(c, "sam"), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagSeen}}, nil).Close()
	})
	if c := ce.change(t, "perso", "INBOX"); c.Flags != 1 || len(c.Removed) != 0 {
		t.Fatalf("flag change: %+v", c)
	}
	if got := readEvents(t, cs); len(got) != 1 {
		t.Fatalf("after a flag change: %+v", got)
	}

	// Moved out by another mail app: gone, with what it was.
	onServer(t, e, func(c *imapclient.Client) {
		if _, err := c.Move(uidsFrom(c, "sam"), "Archive").Wait(); err != nil {
			t.Error(err)
		}
	})
	waitFor(t, "the move", func() bool { got = readEvents(t, cs); return len(got) == 2 })
	out := got[1]
	if out.Kind != "gone" || out.Message != in.Message || out.ID != "gone:"+in.Message || out.Account != "perso" ||
		out.Subject != "Lunch" || out.From != in.From || out.Date != in.Date || out.Snippet != "" {
		t.Fatalf("move %+v", out)
	}
	waitFor(t, "the move's notification", func() bool { return notified() == 2 })

	// Deleted by another mail app: gone.
	onServer(t, e, func(c *imapclient.Client) {
		c.Store(uidsFrom(c, "durand"), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close()
		c.Expunge().Close()
	})
	waitFor(t, "the expunge", func() bool { got = readEvents(t, cs); return len(got) == 3 })
	if del := got[2]; del.Kind != "gone" || del.Subject != "Devis cuisine" || del.ID != "gone:"+del.Message {
		t.Fatalf("expunge %+v", del)
	}
	waitFor(t, "the expunge's notification", func() bool { return notified() == 3 })

	// Moved out by this server: gone once, whether the move or the sync
	// it triggers tells it.
	s := call[searchOut](t, cs, "search_messages", map[string]any{"account": "perso", "subject": "promo"})
	call[moveOut](t, cs, "move", map[string]any{"ids": []string{s.Messages[0].ID}, "to": "archive"})
	waitFor(t, "the own move", func() bool { got = readEvents(t, cs); return len(got) == 4 })
	if own := got[3]; own.Kind != "gone" || own.Message != s.Messages[0].ID || own.Subject != "Promo" {
		t.Fatalf("own move %+v", own)
	}
	deliver(t, e.alice, "INBOX", strings.Replace(samMail, "Lunch", "Dinner", 1))
	waitFor(t, "the next arrival", func() bool { got = readEvents(t, cs); return len(got) >= 5 })
	if len(got) != 5 || got[4].Subject != "Dinner" {
		t.Fatalf("after the own move: %+v", got[3:])
	}
	waitFor(t, "every notification", func() bool { return notified() == 5 })
	if n := notified(); n != 5 {
		t.Fatalf("%d notifications for 5 events", n)
	}
}

// Only messages that left the folder are removed: not those that fell out
// of the window or the cap; and nothing at a first sync or when the
// folder's UIDVALIDITY changed.
func TestSyncRemoved(t *testing.T) {
	e := newEnv(t, rev2)
	deliverAt(t, e.alice, "INBOX", strings.Replace(samMail, "Lunch", "Old", 1), time.Now().AddDate(0, 0, -10))
	a := mustAccount(t, e.cfg.Accounts[0])
	a.timeout = 10 * time.Second
	mc := &mailCache{a: a, opts: testCacheOptions(), bodies: newBodyLRU(1 << 20),
		folders: map[string]*folderCache{}, alias: map[string]string{}}
	run := func(what string) MailboxChange {
		t.Helper()
		var ch MailboxChange
		if err := a.session(context.Background(), func(c *imapclient.Client) (err error) {
			ch, err = mc.syncFolder(c, "INBOX", false)
			return err
		}); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return ch
	}
	subjects := func(ss []Summary) string {
		var out []string
		for _, s := range ss {
			out = append(out, s.Subject)
		}
		return fmt.Sprint(out)
	}

	if ch := run("first"); ch.New != 3 || len(ch.Added) != 0 || len(ch.Removed) != 0 {
		t.Fatalf("first sync: %+v", ch)
	}
	deliver(t, e.alice, "INBOX", samMail)
	if ch := run("arrival"); len(ch.Added) != 1 || len(ch.Removed) != 0 {
		t.Fatalf("arrival: %+v", ch)
	}
	mc.opts.Days = 5 // the window moved past the old one
	if ch := run("window"); ch.Gone != 1 || len(ch.Removed) != 0 {
		t.Fatalf("window: %+v", ch)
	}
	mc.opts.MaxMessages = 2 // the cap drops the oldest of the three
	if ch := run("cap"); ch.Gone != 1 || len(ch.Removed) != 0 {
		t.Fatalf("cap: %+v", ch)
	}
	onServer(t, e, func(c *imapclient.Client) {
		c.Store(uidsFrom(c, "sam"), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close()
		c.Expunge().Close()
	})
	// Lunch expunged (Old was gone from the window already, and stays).
	if ch := run("expunge"); subjects(ch.Removed) != "[Lunch]" {
		t.Fatalf("expunge: %+v", ch)
	}
	onServer(t, e, func(c *imapclient.Client) {
		c.Move(uidsFrom(c, "shop"), "Archive").Wait()
	})
	if ch := run("move"); subjects(ch.Removed) != "[Promo]" {
		t.Fatalf("move: %+v", ch)
	}
	onServer(t, e, func(c *imapclient.Client) {
		c.Store(uidsFrom(c, "durand"), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagFlagged}}, nil).Close()
	})
	if ch := run("flags"); ch.Flags != 1 || len(ch.Added) != 0 || len(ch.Removed) != 0 {
		t.Fatalf("flags: %+v", ch)
	}
	mc.folders["INBOX"].uidValidity++ // as if the server renumbered the folder
	onServer(t, e, func(c *imapclient.Client) {
		c.Store(uidsFrom(c, "durand"), &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close()
		c.Expunge().Close()
	})
	deliver(t, e.alice, "INBOX", samMail)
	if ch := run("uidvalidity"); ch.New == 0 || len(ch.Added) != 0 || len(ch.Removed) != 0 {
		t.Fatalf("uidvalidity: %+v", ch)
	}
}

// Only the INBOX counts, an arrival received long ago is not news, a
// departure is news whatever its age, and the log keeps its last events.
func TestEventsLog(t *testing.T) {
	l := &eventsLog{}
	now := time.Now()
	if n := l.mailChanged(MailboxChange{Account: "perso", Folder: "Sent", Added: []Added{{Summary{ID: "1"}, now}}, Removed: []Summary{{ID: "0"}}}, now, noOne); n != 0 {
		t.Fatalf("Sent gave %d events", n)
	}
	n := l.mailChanged(MailboxChange{Account: "perso", Folder: "INBOX",
		Added:   []Added{{Summary{ID: "2", Subject: "old"}, now.Add(-48 * time.Hour)}, {Summary{ID: "3", Subject: "new", Snippet: "hi"}, now}},
		Removed: []Summary{{ID: "4", Subject: "left", Snippet: "bye"}}}, now, noOne)
	if n != 2 || len(l.events) != 2 ||
		l.events[0] != (mailEvent{ID: "added:3", Kind: "added", Message: "3", Subject: "new", Snippet: "hi"}) ||
		l.events[1] != (mailEvent{ID: "gone:4", Kind: "gone", Message: "4", Subject: "left"}) {
		t.Fatalf("%d %+v", n, l.events)
	}
	for i := range eventsKept + 5 {
		l.mailChanged(MailboxChange{Folder: "INBOX", Removed: []Summary{{ID: fmt.Sprint(i)}}}, now, noOne)
	}
	if len(l.events) != eventsKept || l.events[0].ID != "gone:5" || l.events[eventsKept-1].ID != fmt.Sprintf("gone:%d", eventsKept+4) {
		t.Fatalf("kept %d, first %+v", len(l.events), l.events[0])
	}
}

// A message that lands while the sent mail is read, at the start, is an
// arrival: the sync that follows the reading finds it.
func TestArrivalWhileSentIsRead(t *testing.T) {
	e := newEnv(t, rev2)
	var mu sync.Mutex
	sent := 0
	e.imap.selected = func(user, folder string) {
		if user != "alice@example.com" || folder != "Sent" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if sent++; sent == 2 { // the first sync's, then the reading's
			deliver(t, e.alice, "INBOX", samMail)
		}
	}
	m, err := NewMailer(e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	arrived := make(chan Added, 10)
	m.OnChange = func(c MailboxChange) {
		for _, a := range c.Added {
			arrived <- a
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	m.StartCache(ctx, testCacheOptions())
	select {
	case a := <-arrived:
		if a.Subject != "Lunch" {
			t.Errorf("arrived: %+v", a)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the message that came meanwhile is told to no one")
	}
}
