package main

import (
	"strings"
	"testing"
	"time"
)

// noOne is a mailbox whose sent mail was not read.
func noOne(string, string) *bool { return nil }

const oldSent = `From: alice@example.com
To: "Durand, Jean" <Jean.Durand@example.org>
Cc: copy@example.org
Subject: Cuisine
Date: Mon, 02 Mar 2020 12:00:00 +0100
Message-ID: <old-sent@example.com>
MIME-Version: 1.0
Content-Type: text/plain; charset=utf-8

Bonjour`

func said(b *bool) string {
	if b == nil {
		return "not known"
	}
	if *b {
		return "yes"
	}
	return "no"
}

// A message says whether the user already wrote to its sender, from any
// account and however long ago; nothing is said while it is not known.
func TestKnownSender(t *testing.T) {
	e := newEnv(t, rev2)
	deliver(t, e.alice, "Sent", oldSent)
	ce := connectCached(t, e, testCacheOptions())
	for _, a := range ce.m.accounts {
		waitFor(t, "the sent mail of "+a.Name, func() bool { _, ok := a.cache.wroteTo(""); return ok })
	}
	from := map[string]string{}
	for _, s := range call[searchOut](t, ce.cs, "search_messages", map[string]any{}).Messages {
		from[s.Account+" "+addrIn(s.From)] = said(s.KnownSender)
		if m := call[Message](t, ce.cs, "read_message", map[string]any{"id": s.ID}); said(m.KnownSender) != said(s.KnownSender) {
			t.Errorf("%s read: %s, listed: %s", s.From, said(m.KnownSender), said(s.KnownSender))
		}
	}
	for who, want := range map[string]string{"perso jean.durand@example.org": "yes", "pro jean.durand@example.org": "yes", "perso news@shop.example": "no"} {
		if from[who] != want {
			t.Errorf("%s: %q, want %s (%v)", who, from[who], want, from)
		}
	}

	// What this server sends counts at once, and an arrival says it too.
	call[sendOut](t, ce.cs, "send_message", map[string]any{"account": "perso", "to": []string{"sam@example.org"}, "subject": "x", "body": "y"})
	if k := ce.m.knows("perso", "Sam@example.org"); said(k) != "yes" {
		t.Errorf("after sending: %s", said(k))
	}

	live := connect(t, e.cfg)
	for _, s := range call[searchOut](t, live, "search_messages", map[string]any{}).Messages {
		if s.KnownSender != nil {
			t.Errorf("without the cache: %s says %s", s.From, said(s.KnownSender))
		}
	}
}

// A failed reading of the sent mail is not tried again at once.
func TestLearnWaitsAfterAFailure(t *testing.T) {
	mc, now := &mailCache{}, time.Now()
	if !mc.toLearn(now) || mc.toLearn(now.Add(time.Minute)) || !mc.toLearn(now.Add(learnAgain)) {
		t.Error("read again too soon, or never")
	}
	if mc.learned = true; mc.toLearn(now.Add(10 * learnAgain)) {
		t.Error("read again once known")
	}
}

// A message about to be sent shows who it goes to and who of them is new,
// a draft its text too, and nothing leaves.
func TestPreviewMessage(t *testing.T) {
	e := newEnv(t, rev2)
	deliver(t, e.alice, "Sent", oldSent)
	ce := connectCached(t, e, testCacheOptions())
	for _, a := range ce.m.accounts {
		waitFor(t, "the sent mail of "+a.Name, func() bool { _, ok := a.cache.wroteTo(""); return ok })
	}
	mail := map[string]any{"account": "perso", "to": []string{"Jean <jean.durand@example.org>", "Sam <sam@example.net>"},
		"bcc": []string{"hidden@example.net"}, "subject": "Devis", "body": "Bonjour Jean"}
	p := call[previewOut](t, ce.cs, "preview_message", mail)
	if p.To != "Jean <jean.durand@example.org>, Sam <sam@example.net>, hidden@example.net" || p.New != "sam@example.net, hidden@example.net" || p.Body != "" {
		t.Errorf("a new message: %+v", p)
	}
	d := call[draftOut](t, ce.cs, "create_draft", mail)
	p = call[previewOut](t, ce.cs, "preview_message", map[string]any{"draft_id": d.ID})
	if !strings.Contains(p.To, "hidden@example.net") || p.New != "sam@example.net, hidden@example.net" || p.Subject != "Devis" || strings.TrimSpace(p.Body) != "Bonjour Jean" {
		t.Errorf("a draft: %+v", p)
	}
	s := call[searchOut](t, ce.cs, "search_messages", map[string]any{"account": "perso", "subject": "devis"})
	p = call[previewOut](t, ce.cs, "preview_message", map[string]any{"reply_to": s.Messages[0].ID, "body": "Merci"})
	if !strings.Contains(p.To, "jean.durand@example.org") || p.New != "" {
		t.Errorf("a reply: %+v", p)
	}
	if n := len(e.smtp.messages()); n != 0 {
		t.Errorf("%d messages sent", n)
	}
	res, err := ce.cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range res.Tools {
		if _, ok := tool.Meta["eriphe/reads"]; ok != (tool.Name == "send_message") {
			t.Errorf("%s reads for its card: %v", tool.Name, ok)
		}
	}
}
