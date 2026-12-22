package main

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func subjectTitles(t *testing.T, c *core) []string {
	t.Helper()
	open, err := c.subjectsOpen()
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, s := range open {
		out = append(out, s.Title)
	}
	return out
}

func mustSubject(t *testing.T, c *core, title string, weight int, refs ...string) subjectRow {
	t.Helper()
	s, err := c.openSubject(subjectRow{Title: title, Weight: weight, Refs: refs, Author: byKeeper})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func wantTitles(t *testing.T, c *core, want ...string) {
	t.Helper()
	if got := subjectTitles(t, c); !slices.Equal(got, want) {
		t.Fatalf("subjects %v, want %v", got, want)
	}
}

// Subjects come by weight until ordered; what the order leaves out follows,
// but for the urgent, which stays first.
func TestSubjectsOrder(t *testing.T) {
	c, _ := attentionCore(t, at(t, "2026-11-04", "10:00"))
	a := mustSubject(t, c, "a", 3)
	mustSubject(t, c, "b", 3)
	d := mustSubject(t, c, "d", 2)
	mustSubject(t, c, "e", 4)
	wantTitles(t, c, "e", "a", "b", "d")
	if err := c.orderSubjects([]int64{d.ID, 999, a.ID}); err != nil {
		t.Fatal(err)
	}
	wantTitles(t, c, "d", "a", "e", "b")
	mustSubject(t, c, "u", 5)
	wantTitles(t, c, "u", "d", "a", "e", "b")
	c.orderSubjects([]int64{a.ID})
	wantTitles(t, c, "u", "a", "d", "e", "b")
}

// The user's decision wins: what the keeper wrote from before it is
// refused, whether the subject is still open or not.
func TestSubjectDecisionWins(t *testing.T) {
	c, _ := attentionCore(t, at(t, "2026-11-04", "10:00"))
	s := mustSubject(t, c, "a", 3)
	if err := c.decideSubject(s.ID, decideAnswered, "yes, but shorter"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.editSubject(s.ID, s.Rev, subjectEdit{Title: ptr("old news")}); !errors.Is(err, errSubjectDecided) {
		t.Fatalf("a stale write: %v", err)
	}
	now, _ := c.subject(s.ID)
	if now.Title != "a" || now.Said != "yes, but shorter" {
		t.Fatalf("%+v", now)
	}
	if _, err := c.editSubject(s.ID, now.Rev, subjectEdit{Title: ptr("shorter")}); err != nil {
		t.Fatalf("read again: %v", err)
	}
	now, _ = c.subject(s.ID)
	c.decideSubject(s.ID, decideDone, "fine")
	if _, err := c.editSubject(s.ID, now.Rev, subjectEdit{Title: ptr("again")}); !errors.Is(err, errSubjectDecided) {
		t.Fatalf("a write on a subject the user closed: %v", err)
	}
	wantTitles(t, c)
}

// Put off, a subject goes last and stays there when only its words change;
// something new on it brings it back.
func TestSubjectPutOff(t *testing.T) {
	c, _ := attentionCore(t, at(t, "2026-11-04", "10:00"))
	a := mustSubject(t, c, "a", 4)
	mustSubject(t, c, "b", 2)
	c.decideSubject(a.ID, decideLater, "")
	wantTitles(t, c, "b", "a")
	now, _ := c.subject(a.ID)
	c.editSubject(a.ID, now.Rev, subjectEdit{Show: ptr("the same, clearer")})
	wantTitles(t, c, "b", "a")
	c.editSubject(a.ID, now.Rev, subjectEdit{Refs: &[]string{"task:t-2"}})
	wantTitles(t, c, "a", "b")
}

// The subject in front does not move while the user reads it: a change is
// held until they write or another comes in front, and a decision drops it.
func TestSubjectInFrontIsHeld(t *testing.T) {
	c, _ := attentionCore(t, at(t, "2026-11-04", "10:00"))
	a, b := mustSubject(t, c, "a", 3), mustSubject(t, c, "b", 3)
	if err := c.bringSubject(a.ID); err != nil {
		t.Fatal(err)
	}
	for _, e := range []subjectEdit{{Title: ptr("a2")}, {Show: ptr("more")}} {
		if held, err := c.editSubject(a.ID, a.Rev, e); err != nil || !held {
			t.Fatalf("held %v, %v", held, err)
		}
	}
	if _, err := c.editSubject(a.ID, a.Rev, subjectEdit{Weight: ptr(9)}); err == nil {
		t.Error("a wrong change was held")
	}
	wantTitles(t, c, "a", "b")
	if err := c.userSpoke(); err != nil {
		t.Fatal(err)
	}
	wantTitles(t, c, "a2", "b")
	if s, _ := c.subject(a.ID); s.Show != "more" {
		t.Errorf("the first change was lost: %+v", s)
	}
	now, _ := c.subject(a.ID)
	c.editSubject(a.ID, now.Rev, subjectEdit{Close: true})
	wantTitles(t, c, "a2", "b")
	c.bringSubject(b.ID)
	wantTitles(t, c, "b")

	c.editSubject(b.ID, b.Rev, subjectEdit{Title: ptr("b2")})
	c.decideSubject(b.ID, decideAnswered, "no")
	c.userSpoke()
	wantTitles(t, c, "b")
}

// A subject past its time leaves by itself, never from under the user.
func TestSubjectExpires(t *testing.T) {
	c, _ := attentionCore(t, at(t, "2026-11-04", "10:00"))
	a := mustSubject(t, c, "a", 3)
	if _, err := c.openSubject(subjectRow{Title: "late", Weight: 3, Expires: time.Now().Add(-time.Hour)}); err == nil {
		t.Error("opened already past its time")
	}
	c.bringSubject(a.ID)
	c.store.db.Exec(`UPDATE subjects SET expires = ? WHERE id = ?`, time.Now().Add(-time.Minute).Unix(), a.ID)
	wantTitles(t, c, "a")
	c.bringSubject(0)
	wantTitles(t, c)
	if s, _ := c.subject(a.ID); s.State != subjectExpired {
		t.Errorf("state %s", s.State)
	}
}

// An urgent item opens a subject at once, first; one a subject is about
// already opens none; it leaves with its item. Lighter ones open none.
func TestUrgentItemOpensASubject(t *testing.T) {
	c, _ := attentionCore(t, at(t, "2026-11-04", "10:00"))
	n, m := workNode(t, c, ""), workNode(t, c, "")
	mustSubject(t, c, "a", 4)
	c.signal(signalIn{Node: n, Weight: 4, Why: "a bill"})
	c.signal(signalIn{Node: n, Ref: "alert:1", Weight: 5, Why: "the site is down"})
	c.signal(signalIn{Node: n, Ref: "alert:1", Weight: 5, Why: "still down"})
	wantTitles(t, c, "the site is down", "a")
	mustSubject(t, c, "known", 3, "alert:2")
	c.signal(signalIn{Node: m, Ref: "alert:2", Weight: 5, Why: "worse"})
	wantTitles(t, c, "the site is down", "a", "known")
	c.attentionDone("alert:1")
	wantTitles(t, c, "a", "known")
}

// Subjects change nothing of what an item sends or lights.
func TestSubjectsSendNothing(t *testing.T) {
	c, b := attentionCore(t, at(t, "2026-11-04", "10:00"))
	s := mustSubject(t, c, "a", 5)
	c.bringSubject(s.ID)
	c.decideSubject(s.ID, decideDone, "")
	if n := pushedCount(c, b); n != 0 {
		t.Fatalf("%d pushes for a subject", n)
	}
	id := workNode(t, c, "")
	out, err := c.signal(signalIn{Node: id, Weight: 5, Why: "down"})
	if err != nil || out.Outcome != signalSent {
		t.Fatalf("%+v, %v", out, err)
	}
	if n := pushedCount(c, b); n != 1 {
		t.Fatalf("%d pushes, want the item's own", n)
	}
	if g := c.graphRow(mustSum(t, c, id)); g.Attention == nil || g.Attention.Weight != 5 {
		t.Fatalf("not lit: %+v", g.Attention)
	}
}
