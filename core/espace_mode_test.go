package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

func putMode(t *testing.T, tw *testWeb, csrf, mode string) {
	t.Helper()
	if code, _ := gesture(t, tw, csrf, "PUT", "/api/espace/mode", map[string]string{"mode": mode}); code != http.StatusNoContent {
		t.Fatalf("mode %s: %d", mode, code)
	}
}

func openIn(t *testing.T, tw *testWeb, csrf, id string) {
	t.Helper()
	if code, _ := gesture(t, tw, csrf, "PUT", "/api/espace/view", espaceView{Open: []string{id}, Talk: id}); code != http.StatusNoContent {
		t.Fatalf("view: %d", code)
	}
}

// The graph is the display until the user chose, and an unknown one is
// refused.
func TestEspaceMode(t *testing.T) {
	tw, csrf := graphWeb(t)
	if tw.c.espaceMode() != modeGraph {
		t.Fatalf("display %q before any choice", tw.c.espaceMode())
	}
	if code, _ := gesture(t, tw, csrf, "PUT", "/api/espace/mode", map[string]string{"mode": "3d"}); code != http.StatusBadRequest {
		t.Fatalf("an unknown display: %d", code)
	}
	if code, _ := gesture(t, tw, "", "PUT", "/api/espace/mode", map[string]string{"mode": modeFlux}); code != http.StatusForbidden {
		t.Fatalf("without CSRF: %d", code)
	}
	putMode(t, tw, csrf, modeFlux)
	openIn(t, tw, csrf, mustNode(t, tw.c, nodestore.New{Title: "Plan"}))
	if !tw.c.flux() {
		t.Fatal("a view written by a tab changed the display")
	}
}

// On the graph, opening a node is what puts its light out. In Flux it
// answers nothing: what waits leaves with the subject about it.
func TestFluxOpeningANodeAnswersNothing(t *testing.T) {
	tw, csrf := graphWeb(t)
	c := tw.c
	id := mustNode(t, c, nodestore.New{Title: "Devis"})
	lit := func() bool { return c.graphRow(mustSum(t, c, id)).Attention != nil }
	raise := func() {
		t.Helper()
		if _, err := c.signal(signalIn{Node: id, Ref: "mail:1", Weight: 3, Why: "Le devis est prêt", Source: "brain"}); err != nil {
			t.Fatal(err)
		}
		if !lit() {
			t.Fatal("not lit by a signal")
		}
	}
	raise()
	openIn(t, tw, csrf, id)
	if lit() {
		t.Fatal("graph: still lit once opened")
	}
	putMode(t, tw, csrf, modeFlux)
	raise()
	openIn(t, tw, csrf, id)
	if !lit() {
		t.Fatal("flux: opened, it left unanswered")
	}
	s := mustSubject(t, c, "Le devis", 3, "mail:1")
	if err := c.decideSubject(s.ID, decideLater, "demain"); err != nil || !lit() {
		t.Fatalf("put off, it left: %v", err)
	}
	if err := c.decideSubject(s.ID, decideDone, "ok"); err != nil || lit() {
		t.Fatalf("settled, still lit: %v", err)
	}
}

// What comes on the subject in front is not sent, and waits for its answer.
func TestFluxSignalInFront(t *testing.T) {
	c, b := attentionCore(t, at(t, "2026-11-04", "10:00"))
	id := workNode(t, c, "")
	c.store.set(espaceModeKey, modeFlux)
	c.store.set(espaceViewKey, `{"open":["`+id+`"]}`)
	c.push.seen("tab", true)
	c.signal(signalIn{Node: id, Weight: 4, Why: "La réponse est là"})
	if n := pushedCount(c, b); n != 0 {
		t.Errorf("sent %d while in front", n)
	}
	if g := c.graphRow(mustSum(t, c, id)); g.Attention == nil {
		t.Error("in front, it left the queue unanswered")
	}
}

// Back from an absence, the user is told once when they had left, on
// whatever screen.
func TestEspaceBack(t *testing.T) {
	tw, csrf := graphWeb(t)
	c := tw.c
	now := time.Now()
	said := func(at time.Time) {
		t.Helper()
		if _, err := c.store.db.Exec(`INSERT INTO messages (time, role, text, delivered) VALUES (?, ?, 'x', 1)`, at.Unix(), roleUser); err != nil {
			t.Fatal(err)
		}
	}
	back := func() string {
		t.Helper()
		_, out := gesture(t, tw, csrf, "GET", "/api/espace/back", nil)
		left, _ := out["left"].(string)
		return left
	}
	if got := back(); got != "" {
		t.Fatalf("never seen, yet back from %q", got)
	}
	left := now.Add(-3 * time.Hour)
	said(left)
	said(now.Add(-time.Minute))
	got := back()
	if at, err := time.Parse(time.RFC3339, got); err != nil || at.Unix() != left.Unix() {
		t.Fatalf("left %q, want %s", got, left)
	}
	if code, _ := gesture(t, tw, csrf, "PUT", "/api/espace/back", map[string]string{"left": got}); code != http.StatusNoContent {
		t.Fatalf("seen: %d", code)
	}
	if got := back(); got != "" {
		t.Fatalf("told twice: %q", got)
	}
}
