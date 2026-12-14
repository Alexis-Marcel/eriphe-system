package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// Who the user already wrote to, read from the Sent folder of each account
// and kept in memory: a message says whether its sender is one of them
// (known_sender), and what is about to be sent, which recipients are not.
// It helps to sort mail and to notice a wrong address; it is no security: a
// sender can write any From, and nothing is allowed because of it.

// wroteMax bounds how many sent messages are read, the newest first.
const wroteMax = 20000

// learn reads the recipients of every sent message, once per cache: later
// ones come with the syncs of Sent, and with what this server sends.
func (mc *mailCache) learn(c *imapclient.Client) error {
	if _, err := mc.a.cachedFolders(c); err != nil {
		return err
	}
	var got []string
	// An account with no Sent folder wrote to no one we can tell.
	if folder, err := mc.a.resolveFolder(c, "sent"); err != nil {
		log.Printf("mail cache account=%s: no sent folder to know who was written to: %s", mc.a.logName(), mc.a.scrub(err))
	} else {
		sel, err := mc.a.selectFolder(c, folder, 0, true)
		if err != nil {
			return err
		}
		n := sel.NumMessages
		first := uint32(1)
		if n > wroteMax {
			first = n - wroteMax + 1
		}
		for i := first; i <= n; i += 500 {
			var set imap.SeqSet
			set.AddRange(i, min(i+499, n))
			msgs, err := c.Fetch(set, &imap.FetchOptions{Envelope: true}).Collect()
			if err != nil {
				return fmt.Errorf("recipients of %q: %w", folder, err)
			}
			for _, m := range msgs {
				got = append(got, recipientsOf(m.Envelope)...)
			}
		}
	}
	mc.remember(got)
	mc.mu.Lock()
	mc.learned = true
	n := len(mc.wrote)
	mc.mu.Unlock()
	log.Printf("mail cache account=%s: %d addresses written to", mc.a.logName(), n)
	return nil
}

// learnAgain is how long a failed reading of the sent mail waits: it may
// have cost the connection, and the cache must not spend its time on it.
const learnAgain = time.Hour

// toLearn tells whether the sent mail is to be read now; asked, it is not
// again before learnAgain, whatever becomes of this reading.
func (mc *mailCache) toLearn(now time.Time) bool {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	if mc.learned || now.Before(mc.learnAt) {
		return false
	}
	mc.learnAt = now.Add(learnAgain)
	return true
}

// remember adds addresses the user wrote to.
func (mc *mailCache) remember(addrs []string) {
	if mc == nil {
		return
	}
	mc.mu.Lock()
	defer mc.mu.Unlock()
	if mc.wrote == nil {
		mc.wrote = map[string]bool{}
	}
	for _, a := range addrs {
		mc.wrote[strings.ToLower(a)] = true
	}
}

// wroteTo tells whether the account wrote to an address, and whether all
// its sent mail was read.
func (mc *mailCache) wroteTo(addr string) (wrote, learned bool) {
	if mc == nil {
		return false, false
	}
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	return mc.wrote[strings.ToLower(addr)], mc.learned
}

// recipientsOf are the addresses a message went to.
func recipientsOf(e *imap.Envelope) []string {
	if e == nil {
		return nil
	}
	var out []string
	for _, l := range [][]imap.Address{e.To, e.Cc, e.Bcc} {
		for _, a := range l {
			if addr := a.Addr(); addr != "" {
				out = append(out, addr)
			}
		}
	}
	return out
}

// knows tells whether the user already wrote to an address from any of
// their accounts, or it is their own; nil when it is not known: the sent
// mail of the account concerned was not read (no cache, or just started).
func (m *Mailer) knows(account, addr string) *bool {
	if addr == "" {
		return nil
	}
	read := false
	for _, a := range m.accounts {
		wrote, learned := a.cache.wroteTo(addr)
		if wrote || strings.EqualFold(a.Address, addr) {
			return ptr(true)
		}
		read = read || learned && a.Name == account
	}
	if !read {
		return nil
	}
	return ptr(false)
}

// addrIn is the address of a sender as fmtAddr writes it.
func addrIn(from string) string {
	if i := strings.LastIndex(from, "<"); i >= 0 && strings.HasSuffix(from, ">") {
		return from[i+1 : len(from)-1]
	}
	return from
}

// --- What is about to be sent ---

type previewOut struct {
	To      string `json:"to" jsonschema:"every recipient, copies and blind copies included"`
	New     string `json:"new,omitempty" jsonschema:"the recipients the user never wrote to; absent when there are none or it is not known"`
	Subject string `json:"subject,omitempty"`
	Body    string `json:"body,omitempty" jsonschema:"the text of a draft"`
}

// preview says what send_message would send with the same arguments: who it
// goes to, which of them are new, and, for a draft, its subject and text.
func (m *Mailer) preview(ctx context.Context, in sendIn) (previewOut, error) {
	a, err := m.sender(in)
	if err != nil {
		return previewOut{}, err
	}
	var out previewOut
	var to, addrs []string
	if in.DraftID != "" {
		r, err := parseRef(in.DraftID)
		if err != nil {
			return previewOut{}, err
		}
		err = a.session(ctx, func(c *imapclient.Client) error {
			if _, err := a.selectFolder(c, r.Folder, r.UIDValidity, true); err != nil {
				return err
			}
			h, err := a.fetchOne(c, r.UID, &imap.FetchOptions{UID: true, Envelope: true,
				BodyStructure: &imap.FetchItemBodyStructure{Extended: true}})
			if err != nil {
				return err
			}
			if e := h.Envelope; e != nil {
				out.Subject = e.Subject
				to = slices.Concat(fmtAddrs(e.To), fmtAddrs(e.Cc), fmtAddrs(e.Bcc))
				addrs = recipientsOf(e)
			}
			part, _ := analyse(h.BodyStructure)
			if part == nil {
				return nil
			}
			sec := *part.section
			sec.Partial = &imap.SectionPartial{Offset: 0, Size: maxRawPart}
			b, err := a.fetchOne(c, r.UID, &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{&sec}})
			if err != nil {
				return err
			}
			out.Body, _ = truncate(makeBody(part, b.FindBodySection(&sec), m.cfg.MaxBodyChars).text, m.cfg.MaxBodyChars)
			return nil
		})
		if err != nil {
			return previewOut{}, err
		}
	} else {
		d := &Draft{To: in.To, Cc: in.Cc, Bcc: in.Bcc, Subject: in.Subject, Body: in.Body, ReplyTo: in.ReplyTo, ReplyAll: in.ReplyAll}
		var msg *Outgoing
		if in.ReplyTo == "" {
			msg, err = a.prepare(nil, d) // nothing to read
		} else {
			err = a.session(ctx, func(c *imapclient.Client) error {
				var err error
				msg, err = a.prepare(c, d)
				return err
			})
		}
		if err != nil {
			return previewOut{}, err
		}
		out.Subject = msg.Subject
		for _, x := range slices.Concat(msg.To, msg.Cc, msg.Bcc) {
			to = append(to, plainAddr(x.Name, x.Address))
			addrs = append(addrs, x.Address)
		}
	}
	out.To = strings.Join(to, ", ")
	var unknown []string
	for _, x := range addrs {
		if k := m.knows(a.Name, x); k != nil && !*k && !slices.Contains(unknown, x) {
			unknown = append(unknown, x)
		}
	}
	out.New = strings.Join(unknown, ", ")
	return out, nil
}

// plainAddr writes an address to be read: Name <address>.
func plainAddr(name, addr string) string {
	if name == "" || name == addr {
		return addr
	}
	return name + " <" + addr + ">"
}
