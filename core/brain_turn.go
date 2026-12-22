package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync"
)

// The brain's current turn. It starts when eriphe-core delivers it a message
// of mine (tendBrain); a delivery of events only goes on with it.

type brainTurn struct {
	mu        sync.Mutex
	from, to  int                  // the seqs of the messages delivered in this turn
	eventSeq  int                  // the brain task's last event when the turn started
	node      string               // the node the turn is about: the last one it named (node_turn.go)
	talk      string               // the node its answer belongs to, "" for the home (node_turn.go)
	filed     bool                 // the brain wrote a node in this turn: its answer needs no filing (node_net.go)
	answer    int                  // its answer is the brain's messages past this seq; 0: no answer to file (node_net.go)
	asked     bool                 // it answers messages of the user's, not events or a wake only (node_turn.go)
	home      bool                 // the user.s message, said in a node, is not about it: the turn answers as at the home (node_turn.go)
	namedRefs []string             // the entities my messages of the turn name (names.go)
	keep      func(brainTurnState) // stores it, so a restart of eriphe-core does not forget it
	budget    turnBudget           // what this delivery spent: never kept (brain_budget.go)
}

// brainTurnState is the turn as the store keeps it (kv brain_turn).
type brainTurnState struct {
	From     int      `json:"from"`
	To       int      `json:"to"`
	EventSeq int      `json:"event_seq"`
	Node     string   `json:"node,omitempty"`
	Talk     string   `json:"talk,omitempty"`
	Filed    bool     `json:"filed,omitempty"`
	Answer   int      `json:"answer,omitempty"`
	Named    []string `json:"named,omitempty"`
	Asked    bool     `json:"asked,omitempty"`
	Home     bool     `json:"home,omitempty"`
}

// span is the seqs of the messages delivered in this turn; 0, 0 if none.
func (t *brainTurn) span() (int, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.from, t.to
}

// load restores the kept turn.
func (t *brainTurn) load(raw string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var st brainTurnState
	if raw == "" || json.Unmarshal([]byte(raw), &st) != nil {
		return
	}
	t.from, t.to, t.eventSeq, t.node, t.talk, t.filed, t.namedRefs, t.answer, t.asked, t.home = st.From, st.To, st.EventSeq, st.Node, st.Talk, st.Filed, st.Named, st.Answer, st.Asked, st.Home
}

// save is called with t.mu held.
func (t *brainTurn) save() {
	if t.keep != nil {
		t.keep(brainTurnState{t.from, t.to, t.eventSeq, t.node, t.talk, t.filed, t.answer, append([]string(nil), t.namedRefs...), t.asked, t.home})
	}
}

func (t *brainTurn) start(from, to, eventSeq int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.from, t.to, t.eventSeq, t.node, t.talk, t.filed, t.namedRefs = from, to, eventSeq, "", "", false, nil
	t.answer = to // what it writes past the messages delivered answers them; none delivered, nothing to file
	t.asked = from != 0
	t.home = false
	t.budget = newTurnBudget(1)
	t.save()
}

// goOn extends the turn over a delivery of events only (or a resumed
// session): my messages of the turn stay its own for what it writes.
func (t *brainTurn) goOn(from, to, eventSeq int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.from == 0 {
		t.from = from
	}
	t.to, t.eventSeq = max(t.to, to), eventSeq
	t.filed = false // a new answer: the net looks at it alone (node_net.go)
	t.answer = to   // past what it was just given; given nothing, nothing to file
	t.asked = false // events or a wake: no request of the user's to answer now
	t.home = false
	t.budget = newTurnBudget(1) // a delivery: a fresh budget (brain_budget.go)
	t.save()
}

// join adds to the turn what the user wrote while it goes on: it answers
// them from there.
func (t *brainTurn) join(from, to int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.from == 0 {
		t.from = from
	}
	t.to, t.asked = max(t.to, to), true
	t.save()
}

// answersUser makes the turn gone on over events answer the user: one of
// them tells what came of their Oui or Non on a card (nodeEvent). It
// keeps its context: only who it answers changes.
func (t *brainTurn) answersUser() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.asked = true
	t.save()
}

func (t *brainTurn) snapshot() (from, to, eventSeq int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.from, t.to, t.eventSeq
}

// ownerMessage reads a message I wrote, from a source_ref "msg:N" (or "#N"):
// never one that may not be my words (fromUntrusted: an untrusted
// channel's, a page's ask: link).
func (c *core) ownerMessage(ref string) (*Message, bool) {
	seq, ok := parseMsgRef(ref)
	if !ok {
		return nil, false
	}
	msgs, err := c.store.messagesAfter(seq-1, 1)
	if err != nil || len(msgs) == 0 || msgs[0].Seq != seq || msgs[0].Role != roleUser || c.fromUntrusted(seq) {
		return nil, false
	}
	return &msgs[0], true
}

func parseMsgRef(ref string) (int, bool) {
	ref = strings.TrimSpace(ref)
	s, ok := strings.CutPrefix(ref, "msg:")
	if !ok {
		s, ok = strings.CutPrefix(ref, "#")
	}
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n > 0
}
