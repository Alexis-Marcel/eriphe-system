package main

import (
	"net/http"
	"net/url"
	"strings"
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

// On the graph, opening a node is what puts its light out. In Flux, the
// node in front still waits: only an answer, a word or « seen » does.
func TestFluxKeepsAnItemUntilAnswered(t *testing.T) {
	tw, csrf := graphWeb(t)
	c := tw.c
	id := mustNode(t, c, nodestore.New{Title: "Devis", Body: "On signe ?\n\n[Oui](ask:) [Non](ask:)\n"})
	lit := func() bool { return c.graphRow(mustSum(t, c, id)).Attention != nil }
	raise := func() {
		t.Helper()
		if _, err := c.signal(signalIn{Node: id, Weight: 3, Why: "Le devis est prêt", Source: "brain"}); err != nil {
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
		t.Fatal("flux: opening it took it out of the queue")
	}
	if code, _ := gesture(t, tw, csrf, "POST", "/api/nodes/"+id+"/ask", map[string]any{"line": 3, "n": 0}); code != http.StatusNoContent {
		t.Fatalf("ask: %d", code)
	}
	if lit() {
		t.Fatal("flux: still waiting once answered")
	}

	raise()
	if resp, _, _ := tw.post("/messages", url.Values{"text": {"Pas encore"}, "node": {id}}, csrf); resp != http.StatusNoContent || lit() {
		t.Fatalf("flux: a word about it: %d, lit %v", resp, lit())
	}

	raise()
	if code, _ := gesture(t, tw, csrf, "POST", "/api/nodes/"+id+"/attention", map[string]string{"do": "seen"}); code != http.StatusNoContent || lit() {
		t.Fatalf("flux: seen: %d, lit %v", code, lit())
	}
	if code, _ := gesture(t, tw, csrf, "POST", "/api/nodes/"+id+"/attention", map[string]string{"do": "x"}); code != http.StatusBadRequest {
		t.Fatalf("an unknown gesture: %d", code)
	}
}

// Put off, a node waits on, marked; something new on it brings it back. A
// card cannot be seen away: it is put off until its answer.
func TestFluxPutOff(t *testing.T) {
	tw, csrf := graphWeb(t)
	c := tw.c
	putMode(t, tw, csrf, modeFlux)
	id := mustNode(t, c, nodestore.New{Title: "Devis"})
	row := func() *graphAttention { return c.graphRow(mustSum(t, c, id)).Attention }
	act := func(do string) {
		t.Helper()
		if code, _ := gesture(t, tw, csrf, "POST", "/api/nodes/"+id+"/attention", map[string]string{"do": do}); code != http.StatusNoContent {
			t.Fatalf("%s: %d", do, code)
		}
	}
	c.signal(signalIn{Node: id, Weight: 3, Why: "Prêt"})
	act("later")
	if a := row(); a == nil || a.Later == nil || time.Since(a.At) > time.Minute {
		t.Fatalf("put off: %+v", a)
	}
	c.signal(signalIn{Node: id, Ref: "mail:1", Weight: 2, Why: "Une réponse"})
	if a := row(); a == nil || a.Later != nil {
		t.Fatalf("something new came, still put off: %+v", a)
	}
	c.store.db.Exec(`INSERT INTO attention (ref, node, weight, why, time) VALUES ('perm:t:1', ?, 4, 'Une permission', 1)`, id)
	act("seen")
	if a := row(); a == nil || a.Why != "Une permission" || a.Later == nil {
		t.Fatalf("a permission was seen away: %+v", a)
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

// What Eriphe is told of Flux is said in Flux only, with the subject in
// front; a page's format too.
func TestFluxInstructions(t *testing.T) {
	tw, csrf := graphWeb(t)
	c := tw.c
	if h := c.turnHead(time.Now()); strings.Contains(h, "flux") {
		t.Fatalf("the graph's turn speaks of Flux: %q", h)
	}
	putMode(t, tw, csrf, modeFlux)
	if h := c.turnHead(time.Now()); !strings.Contains(h, "devant lui : rien") || strings.Contains(h, "{{") {
		t.Fatalf("nothing in front: %q", h)
	}
	id := mustNode(t, c, nodestore.New{Title: "Plan"})
	openIn(t, tw, csrf, id)
	if h := c.turnHead(time.Now()); !strings.Contains(h, "devant lui : nœud "+id) {
		t.Fatalf("the subject in front is not said: %q", h)
	}
	putMode(t, tw, csrf, modeGraph)
	if h := c.turnHead(time.Now()); !strings.Contains(h, "de nouveau le graphe") {
		t.Fatalf("the way back is not said: %q", h)
	}
	if h := c.turnHead(time.Now()); strings.Contains(h, "flux") {
		t.Fatalf("the way back is said twice: %q", h)
	}
	if n := len([]rune(fluxPrompt)); n > 1700 {
		t.Errorf("read at every turn, Flux's lines are %d runes", n)
	}
	for _, key := range []string{"`until`", "`next`", "`waiting`"} { // what the page's head draws (web/espace, flux/Aim.tsx)
		if !strings.Contains(fluxPrompt, key) {
			t.Errorf("%s is not said to the brain", key)
		}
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
