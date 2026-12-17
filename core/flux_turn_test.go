package main

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// The screen goes on at the end of the turn that moved on, not when
// something waits there again, nor after a failure; a card the user
// answered moves on too, once Eriphe's turn about it is over.
func TestFluxLeavesAtTheTurnsEnd(t *testing.T) {
	tw, csrf := graphWeb(t)
	c := tw.c
	putMode(t, tw, csrf, modeFlux)
	id := mustNode(t, c, nodestore.New{Title: "Devis"})
	seq := func() int64 { x, _ := c.lastShown(); return x.Seq }
	turn := func(failed bool, during func()) bool {
		t.Helper()
		before := seq()
		c.fluxDelivered("")
		c.turn.start(1, 1, 0)
		c.turn.answersIn(id)
		if _, err := c.fluxMove(fluxMoveIn{Do: "next"}); err != nil {
			t.Fatal(err)
		}
		during()
		if seq() != before {
			t.Fatal("the screen went on during the turn")
		}
		c.fluxTurnEnded(failed)
		return seq() != before
	}
	nothing := func() {}
	if !turn(false, nothing) {
		t.Fatal("the screen stays")
	}
	if turn(true, nothing) {
		t.Fatal("a failed turn moved on")
	}
	if turn(false, func() { c.signal(signalIn{Node: id, Weight: 4, Why: "À valider"}) }) {
		t.Fatal("moved on from what waits again")
	}
	c.fluxDelivered(id)
	before := seq()
	if c.fluxTurnEnded(false); seq() != before {
		t.Fatal("moved on from a card's node where something waits")
	}
	c.nodeAnswered(id)
	c.fluxDelivered(id)
	if c.fluxTurnEnded(false); seq() == before {
		t.Fatal("a card answered does not move on")
	}
}

// A task that ended is nothing to the user: Eriphe reads it, then the
// subject comes with its words; with none, or never read, it is a glance.
func TestFluxComesWithEriphesWords(t *testing.T) {
	tw, csrf := graphWeb(t)
	c := tw.c
	putMode(t, tw, csrf, modeFlux)
	row := func(id string) *graphAttention { return c.graphRow(mustSum(t, c, id)).Attention }
	keep := func(id, state string, at time.Time) { // fluxTaskEnded: this test core has no brain
		c.fluxKeep(map[string]fluxEnd{"t-" + id: {State: state, Node: id, Seq: c.store.lastSeqForTest(), At: at.Unix()}})
	}
	reads := func(says string) *graphAttention {
		t.Helper()
		id := mustNode(t, c, nodestore.New{Title: "Facture"})
		keep(id, stateIdle, time.Now())
		c.fluxTurnEnded(false) // the turn before: it read nothing of this
		if a := row(id); a != nil {
			t.Fatalf("came before Eriphe read it: %+v", a)
		}
		ev, _ := c.store.addNodeMessage(roleEvent, "La tâche a fini son tour", "", id, true)
		c.turn.goOn(int(ev), int(ev), 0)
		c.turn.answersIn(id)
		if says != "" {
			c.store.addNodeMessage(roleBrain, says, "", id, true)
		}
		c.fluxTurnEnded(false)
		return row(id)
	}
	if a := reads("Ta facture est rangée.\n\nVérifie le **montant**."); a == nil || a.Weight != weightProposal || a.Say != "Ta facture est rangée.\n\nVérifie le **montant**." || a.Why != "Ta facture est rangée." {
		t.Fatalf("Eriphe's words: %+v", a)
	}
	if a := reads(""); a == nil || a.Weight != weightBrief || a.Say != "" {
		t.Fatalf("nothing to say: %+v", a)
	}
	for state, weight := range map[string]int{stateIdle: weightBrief, stateFailed: weightBlocksATask} {
		id := mustNode(t, c, nodestore.New{Title: "Jamais lue"})
		keep(id, state, time.Now().Add(-fluxReadMax))
		c.fluxRead(0)
		if a := row(id); a == nil || a.Weight != weight {
			t.Fatalf("%s, never read: %+v", state, a)
		}
	}
	id := mustNode(t, c, nodestore.New{Title: "Question"})
	seq, _ := c.store.addNodeMessage(roleBrain, "C'est la bonne taille ?", "", id, true)
	c.signal(signalIn{Node: id, Ref: "msg:" + strconv.Itoa(int(seq)), Weight: 4, Why: "Eriphe attend ta réponse"})
	if a := row(id); a.Say != "C'est la bonne taille ?" {
		t.Fatalf("its question: %+v", a)
	}
	old := mustNode(t, c, nodestore.New{Title: "Avant Flux"})
	c.signal(signalIn{Node: old, Ref: "task:t-old", Weight: weightProposal, Why: "Tâche finie : Ranger"})
	if a := row(old); a.Weight != weightBrief || strings.Contains(a.Why, "Tâche") {
		t.Fatalf("a task done comes: %+v", a)
	}
	putMode(t, tw, csrf, modeGraph)
	if a := row(id); a.Say != "" || a.Why != "Eriphe attend ta réponse" {
		t.Fatalf("the graph changed: %+v", a)
	}
	if a := row(old); a.Weight != weightProposal {
		t.Fatalf("the graph changed: %+v", a)
	}
}

func (s *Store) lastSeqForTest() (n int) {
	s.db.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM messages`).Scan(&n)
	return n
}
