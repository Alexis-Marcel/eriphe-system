package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// What Flux shows: the subject in front as its scene, its held card, and
// those that come, each ready once its scene is there or was waited for.
func TestSubjectsView(t *testing.T) {
	c, x, a, b := talkCore(t)
	view := func(at time.Time) subjectsView {
		t.Helper()
		v, err := c.subjectsView(at)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	now := time.Now()
	v := view(now)
	if v.Front == nil || v.Front.Subject != a.ID || !slices.Equal(v.Front.Cards, []string{x.Ref}) || v.Front.Ready {
		t.Fatalf("front %+v", v.Front)
	}
	if len(v.Next) != 1 || v.Next[0].ID != b.ID || v.Next[0].Ready {
		t.Fatalf("next %+v", v.Next)
	}
	if v = view(now.Add(sceneWait + time.Minute)); !v.Next[0].Ready {
		t.Error("it waits for its scene for ever")
	}
	if len(v.Cards) != 0 {
		t.Errorf("a card on a subject shows apart: %v", v.Cards)
	}
	if _, err := c.decideCard(t.Context(), x.ID, true, "web"); err != nil {
		t.Fatal(err)
	}
	if v = view(now); len(v.Front.Cards) != 0 {
		t.Errorf("answered, its card still waits: %v", v.Front.Cards)
	}
}

// A card no subject holds shows by itself, once the conductor had the time.
func TestStrayCards(t *testing.T) {
	c := conductorCore(t, at(t, "2026-11-04", "23:30"))
	r := proposedRule(t, c, "topic:mail")
	brainSays(c, "a rule?")
	x := cardOf(t, c, cardRule, r.ID)
	if v, err := c.subjectsView(time.Now()); err != nil || len(v.Cards) != 0 {
		t.Fatalf("at once: %v %v", v.Cards, err)
	}
	later := time.Now().Add(strayAfter + time.Minute)
	if v, _ := c.subjectsView(later); !slices.Equal(v.Cards, []string{x.Ref}) {
		t.Fatalf("out of sight: %v", v.Cards)
	}
	mustSubject(t, c, "a", 3, cardItemRef(x.ID))
	if v, _ := c.subjectsView(later); len(v.Cards) != 0 {
		t.Fatalf("shown twice: %v", v.Cards)
	}
}

// A scene's links are the graph's; a permission it is about is answered on
// its own page.
func TestSubjectsViewLinks(t *testing.T) {
	c, _, a, _ := talkCore(t)
	id := mustNode(t, c, nodestore.New{Title: "Atelier"})
	c.store.db.Exec(`INSERT INTO attention (ref, node, weight, why, time) VALUES ('perm:t1:p1', ?, 4, 'x', 1)`, id)
	show, refs := "Voir [[Atelier]].", []string{"perm:t1:p1"}
	if _, err := c.editSubject(a.ID, a.Rev, subjectEdit{Show: &show, Refs: &refs}); err != nil {
		t.Fatal(err)
	}
	if err := c.userSpoke(); err != nil {
		t.Fatal(err)
	}
	v, err := c.subjectsView(time.Now())
	if err != nil || v.Front.Refs["Atelier"].ID != id {
		t.Fatalf("refs %+v %v", v.Front, err)
	}
	if !strings.HasPrefix(v.Front.Approve, "/settings/approve") {
		t.Errorf("approve %q", v.Front.Approve)
	}
}

// The screen brings a subject, and nothing else; Flux chosen, the
// conductor is told what waited, and the graph leaves nothing in front.
func TestSubjectFrontGesture(t *testing.T) {
	tw, csrf := graphWeb(t)
	c := tw.c
	if c.conf().brain() == nil {
		setBrain(c, &BrainConfig{Agent: "sonnet"})
	}
	id := mustNode(t, c, nodestore.New{Title: "Devis"})
	if _, err := c.signal(signalIn{Node: id, Ref: "mail:1", Weight: 3, Why: "Prêt"}); err != nil {
		t.Fatal(err)
	}
	putMode(t, tw, csrf, modeFlux)
	if k := arrivalKinds(t, c); !slices.Equal(k, []string{arrivalAttention}) {
		t.Fatalf("told %v", k)
	}
	s := mustSubject(t, c, "a", 3)
	put := func(id int64, token string) int {
		code, _ := gesture(t, tw, token, "PUT", "/api/subjects/front", map[string]int64{"id": id})
		return code
	}
	if code := put(s.ID, ""); code != http.StatusForbidden {
		t.Errorf("without CSRF: %d", code)
	}
	if code := put(s.ID+9, csrf); code != http.StatusNotFound {
		t.Errorf("one that left: %d", code)
	}
	if code := put(s.ID, csrf); code != http.StatusNoContent || c.subjectFront() != s.ID {
		t.Fatalf("brought: %d", code)
	}
	putMode(t, tw, csrf, modeGraph)
	if c.subjectFront() != 0 {
		t.Error("on the graph, a subject is in front")
	}
}

// A card on no node reaches the conductor, once.
func TestCardOnNoNodeArrives(t *testing.T) {
	c := conductorCore(t, at(t, "2026-11-04", "23:30"))
	r := proposedRule(t, c, "topic:mail")
	brainSays(c, "a rule?")
	x := cardOf(t, c, cardRule, r.ID)
	c.store.db.Exec(`DELETE FROM arrivals`)
	_, p, _ := c.cardOfRef(cardItemRef(x.ID))
	c.attendCard(x, p, "")
	c.attendCard(x, p, "")
	if k := arrivalKinds(t, c); !slices.Equal(k, []string{arrivalAttention}) {
		t.Fatalf("told %v", k)
	}
}

// An install already in Flux when it gets its conductor: what waited is
// told once.
func TestSubjectsOnOnce(t *testing.T) {
	c := conductorCore(t, at(t, "2026-11-04", "23:30"))
	id := mustNode(t, c, nodestore.New{Title: "Devis"})
	c.store.db.Exec(`INSERT INTO attention (ref, node, weight, why, time) VALUES ('mail:1', ?, 3, 'x', 1)`, id)
	c.subjectsOn()
	c.subjectsOn()
	if k := arrivalKinds(t, c); !slices.Equal(k, []string{arrivalAttention}) {
		t.Fatalf("told %v", k)
	}
}

// What the conductor read and made nothing of is over: the next thing on
// the same node is sent again. What it holds in a subject still waits.
func TestDroppedItemsAreSeen(t *testing.T) {
	c := conductorCore(t, at(t, "2026-11-04", "10:00"))
	n := mustNode(t, c, nodestore.New{Title: "Mails"})
	signalled := func() string {
		out, err := c.signal(signalIn{Node: n, Weight: 4, Why: "Sam attend"})
		if err != nil {
			t.Fatal(err)
		}
		return out.Outcome
	}
	if o := signalled(); o != signalSent {
		t.Fatal(o)
	}
	c.settleRead()
	if len(c.attentionOpen()) != 1 {
		t.Fatal("settled before it was read")
	}
	c.store.db.Exec(`UPDATE arrivals SET read = 1`)
	s := mustSubject(t, c, "Sam", 3, nodeRef(n))
	if c.settleRead(); len(c.attentionOpen()) != 1 {
		t.Fatal("settled while a subject is about it")
	}
	if err := c.saveSubject(s, true); err != nil {
		t.Fatal(err)
	}
	c.settleRead()
	if len(c.attentionOpen()) != 0 {
		t.Fatal("still waits, with no subject")
	}
	if o := signalled(); o != signalSent {
		t.Fatalf("the next one on the node: %s", o)
	}
}

// A card whose proposal is no more is not brought back, pending as it says.
func TestDeadCardIsNoStray(t *testing.T) {
	c := conductorCore(t, at(t, "2026-11-04", "23:30"))
	r := proposedRule(t, c, "topic:mail")
	brainSays(c, "a rule?")
	x := cardOf(t, c, cardRule, r.ID)
	c.store.db.Exec(`UPDATE convo_cards SET ref = 'nothing:1' WHERE id = ?`, x.ID)
	if v, err := c.subjectsView(time.Now().Add(strayAfter + time.Minute)); err != nil || len(v.Cards) != 0 {
		t.Fatalf("%v %v", v.Cards, err)
	}
}
