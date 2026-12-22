package main

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"time"

	"github.com/emersion/go-imap/v2"
)

// A position in the mail: where a reader of mail://events stands in each
// account's INBOX. Every read returns one; a reader that keeps it and reads
// mail://events?after=<position> next gets every arrival since, from the
// cache, whatever happened meanwhile: this server restarted (its first sync
// tells nothing), moved to another machine, or lost its connection for
// days. IMAP numbers the messages of a folder in the order they arrive
// (UIDs, for one UIDVALIDITY), so the arrivals since are those numbered
// above the position's.
//
// It is opaque to the reader: base64url of {"a": {account: {"v":
// UIDVALIDITY, "u": the last UID told, "t": when the account was last
// caught up, unix}}}.

const (
	afterParam = "after"
	// afterRenumbered is how far back arrivals are taken, once, for an
	// account whose INBOX was renumbered (another UIDVALIDITY) or that the
	// position does not hold.
	afterRenumbered = 7 * 24 * time.Hour
	// afterMoved: an arrival received this long before the account was last
	// caught up is an old message moved back to the INBOX, not news.
	afterMoved = 24 * time.Hour
)

type inboxPos struct {
	V uint32   `json:"v"`
	U imap.UID `json:"u"`
	T int64    `json:"t"`
}

type position struct {
	A map[string]inboxPos `json:"a"`
}

func (p position) String() string {
	raw, _ := json.Marshal(p)
	return base64.RawURLEncoding.EncodeToString(raw)
}

var errBadPosition = errors.New("invalid after: give the position a read of mail://events returned")

func parsePosition(s string) (position, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return position{}, errBadPosition
	}
	var p position
	if json.Unmarshal(raw, &p) != nil || p.A == nil {
		return position{}, errBadPosition
	}
	return p, nil
}

// afterOf reads the after parameter of a mail://events URI: "" when none.
func afterOf(uri string) (string, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return "", err
	}
	return u.Query().Get(afterParam), nil
}

// inboxNow is an account's INBOX as the cache holds it, if it is warm and
// followed: its UIDVALIDITY, the last UID the server gave, and its messages
// numbered above after (all of them when after is 0), oldest first.
func (mc *mailCache) inboxNow(after imap.UID) (v uint32, last imap.UID, hs []*header, ok bool) {
	if mc == nil {
		return 0, 0, nil, false
	}
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	_, f := mc.folder("inbox")
	if f == nil {
		return 0, 0, nil, false
	}
	for u, h := range f.msgs {
		if u > after {
			hs = append(hs, h)
		}
	}
	slices.SortFunc(hs, func(a, b *header) int { return cmp.Compare(a.uid, b.uid) })
	return f.uidValidity, f.uidNext - 1, hs, true
}

// here is the position of every account now: where a first reader starts.
// An account not warm yet is only the time (V 0): what arrives after it.
func (m *Mailer) here(now time.Time) position {
	p := position{A: map[string]inboxPos{}}
	for _, a := range m.accounts {
		at := inboxPos{T: now.Unix()}
		if v, last, _, ok := a.cache.inboxNow(^imap.UID(0)); ok {
			at = inboxPos{V: v, U: last, T: now.Unix()}
		}
		p.A[a.Name] = at
	}
	return p
}

// arrivalsAfter is every INBOX arrival after p, at most limit, oldest
// first, and the position after them. An account not warm yet keeps its
// place; one only known by a time (V 0) or new to p (an account added
// since) gives what arrived after that time (the latest of p's); one
// renumbered gives its last afterRenumbered of mail, once. Each account's arrivals come in the order of their numbers; when
// limit cuts the list, each account's place only moves to the last arrival
// given, so the next read goes on from there.
func (m *Mailer) arrivalsAfter(p position, now time.Time, limit int) ([]mailEvent, position) {
	next := position{A: map[string]inboxPos{}}
	var taken int64 // when p was taken: the latest of its times
	for _, at := range p.A {
		taken = max(taken, at.T)
	}
	var queues [][]*header // each account's arrivals, by number
	var names []string
	var starts []inboxPos // each account's place before its first arrival left in its queue
	for _, a := range m.accounts {
		at, had := p.A[a.Name]
		v, last, hs, ok := a.cache.inboxNow(0)
		if !ok {
			if had {
				next.A[a.Name] = at // not warm: its place stays
			}
			continue
		}
		from := time.Unix(at.T, 0).Add(-afterMoved)
		switch {
		case !had && taken == 0, had && at.V != 0 && at.V != v:
			// Renumbered: its last afterRenumbered, as if it had been
			// caught up afterRenumbered-afterMoved ago.
			at = inboxPos{V: v, T: now.Add(-afterRenumbered + afterMoved).Unix()}
			from = time.Unix(at.T, 0).Add(-afterMoved)
		case !had || at.V == 0:
			// Only a time: what arrived after it.
			at = inboxPos{V: v, T: max(at.T, taken)}
			from = time.Unix(at.T, 0).Add(-time.Minute)
		}
		var q []*header
		for _, h := range hs {
			if h.uid > at.U && !h.internal.Before(from) {
				q = append(q, h)
			}
		}
		next.A[a.Name] = inboxPos{V: v, U: max(at.U, last), T: now.Unix()} // caught up, unless cut
		if len(q) > 0 {
			at.U = q[0].uid - 1
			queues, names, starts = append(queues, q), append(names, a.Name), append(starts, at)
		}
	}
	var events []mailEvent
	for len(events) < limit {
		pick := -1
		for i, q := range queues {
			if len(q) > 0 && (pick < 0 || q[0].internal.Before(queues[pick][0].internal)) {
				pick = i
			}
		}
		if pick < 0 {
			break
		}
		h := queues[pick][0]
		queues[pick] = queues[pick][1:]
		s := h.Summary
		events = append(events, mailEvent{ID: "added:" + s.ID, Kind: "added", Message: s.ID, Account: s.Account,
			From: s.From, Subject: s.Subject, Date: s.Date, Snippet: s.Snippet, KnownSender: m.knows(s.Account, addrIn(s.From))})
		starts[pick].U = h.uid
	}
	for i, name := range names {
		if len(queues[i]) > 0 {
			next.A[name] = starts[i] // cut: on from its last arrival given
		}
	}
	return events, next
}
