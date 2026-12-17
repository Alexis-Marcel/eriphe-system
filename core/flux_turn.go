package main

import (
	"encoding/json"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Flux goes at the pace of what Eriphe says. The user reads its answer on
// the subject they wrote about, and only then does the screen go on: a move
// decided in a turn (flux_move) is told to the screen at the turn's end.
// And nothing comes but with Eriphe's own words on why it needs the user: a
// task that ended is no news to them. Eriphe reads it first, and calls them
// with what it says of it; when it says nothing, the subject is a glance.

// fluxReadMax is how long a task's end waits for Eriphe to read it.
const fluxReadMax = 3 * time.Minute

// fluxEndedKey holds the ends of tasks Eriphe did not read yet, by task.
const fluxEndedKey = "flux_ended"

// fluxEnd is one: the task's state, and the conversation's last message then.
type fluxEnd struct {
	State string `json:"state"`
	Node  string `json:"node"`
	Seq   int    `json:"seq"`
	At    int64  `json:"at"`
}

// fluxTurn is what the brain's turn leaves to do at its end. leave and
// acted are not kept: a restart of eriphe-core leaves the subject in front.
type fluxTurn struct {
	mu    sync.Mutex
	leave *nodeShown // flux_move: the subject that goes
	acted string     // the node of the card whose Oui or Non the turn answers
}

// fluxLeaves keeps a move for the turn's end.
func (c *core) fluxLeaves(x nodeShown) {
	c.fluxTurn.mu.Lock()
	defer c.fluxTurn.mu.Unlock()
	c.fluxTurn.leave = &x
}

// fluxDelivered starts a delivery: what the one before left undone is over.
// acted is the node of a card the user answered; "" for none.
func (c *core) fluxDelivered(acted string) {
	c.fluxTurn.mu.Lock()
	defer c.fluxTurn.mu.Unlock()
	c.fluxTurn.leave, c.fluxTurn.acted = nil, acted
}

// fluxEnds are the ends kept; with fluxTurn.mu held.
func (c *core) fluxEnds() map[string]fluxEnd {
	out := map[string]fluxEnd{}
	json.Unmarshal([]byte(c.store.get(fluxEndedKey)), &out)
	return out
}

// fluxTaskEnded keeps the end of a task the user asked for until Eriphe
// read it; false off Flux, or with no brain to read it.
func (c *core) fluxTaskEnded(task, node, state string) bool {
	if !c.flux() || c.conf().brain() == nil {
		return false
	}
	e := fluxEnd{State: state, Node: node, At: time.Now().Unix()}
	c.store.db.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM messages`).Scan(&e.Seq)
	c.fluxTurn.mu.Lock()
	ends := c.fluxEnds()
	ends[task] = e
	c.fluxKeep(ends)
	c.fluxTurn.mu.Unlock()
	time.AfterFunc(fluxReadMax, func() { c.fluxRead(0) })
	return true
}

func (c *core) fluxKeep(ends map[string]fluxEnd) {
	raw := []byte{}
	if len(ends) > 0 {
		raw, _ = json.Marshal(ends)
	}
	c.store.set(fluxEndedKey, string(raw))
}

// fluxRead puts in the queue the ends Eriphe read, the messages up to seq
// `to` delivered (0: none), with its words; and those it did not read in
// time. Said nothing of, what is done is a glance, never sent; what failed
// and was not read calls the user.
func (c *core) fluxRead(to int) {
	c.fluxTurn.mu.Lock()
	ends, due := c.fluxEnds(), map[string]fluxEnd{}
	said := map[string]string{}
	for task, e := range ends {
		var n int
		c.store.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE role = ? AND node = ? AND seq > ? AND seq <= ?`, roleEvent, e.Node, e.Seq, to).Scan(&n)
		if n == 0 && time.Since(time.Unix(e.At, 0)) < fluxReadMax-time.Second {
			continue
		}
		if n > 0 {
			var text string
			c.store.db.QueryRow(`SELECT text FROM messages WHERE role = ? AND node = ? AND answer_to = 0 AND seq > ? ORDER BY seq DESC LIMIT 1`, roleBrain, e.Node, e.Seq).Scan(&text)
			said[task] = text
			e.State = stateIdle // read: what it says, or not, decides
		}
		due[task] = e
		delete(ends, task)
	}
	if len(due) > 0 {
		c.fluxKeep(ends)
	}
	c.fluxTurn.mu.Unlock()
	lang := c.userLang()
	for task, e := range due {
		in := signalIn{Node: e.Node, Ref: refTask + ":" + task, Source: refTask + ":" + task, Asked: true, Weight: weightBrief, Why: tr(lang, "push.flux.done")}
		if line, _ := ackLine(said[task]); line != "" {
			in.Weight, in.Why = weightProposal, line
		} else if e.State != stateIdle {
			in.Weight, in.Why = weightBlocksATask, tr(lang, "push.flux.failed")
		}
		if _, err := c.signal(in); err != nil {
			log.Printf("attention: task %s: %v", task, err)
		}
	}
}

// fluxTurnEnded is the end of a turn of the brain's, its answer written.
// What it read comes, with its words (fluxRead). Then the screen goes on
// from the subject it moved on from, or whose card the user answered,
// unless something waits there again (a card it raised, its question); a
// turn that failed moves nothing.
func (c *core) fluxTurnEnded(failed bool) {
	c.fluxTurn.mu.Lock()
	leave, acted := c.fluxTurn.leave, c.fluxTurn.acted
	c.fluxTurn.leave, c.fluxTurn.acted = nil, ""
	c.fluxTurn.mu.Unlock()
	if !failed {
		_, to := c.turn.span()
		c.fluxRead(to)
	}
	if !c.flux() {
		return
	}
	if talk := c.turn.talkNode(); talk != "" {
		c.nodeMoved(talk, false) // what it says there (nodeSays)
	}
	if leave == nil && acted != "" {
		leave = &nodeShown{Node: acted, By: byBrain, Leave: true}
	}
	if leave == nil || failed || leave.Node != "" && c.nodeWaitsNow(leave.Node) {
		return
	}
	c.askScreen(*leave)
}

// nodeWaitsNow tells whether something waits on a node, not put off.
func (c *core) nodeWaitsNow(id string) bool {
	return len(c.attentionWhere(`node = ? AND later = 0 AND (seen = 0 OR ref LIKE 'card:%')`, id)) > 0
}

// nodeSays is what Eriphe said on its own of what waits on a node, since
// the last of it came: the words the subject comes with. "" when it said
// nothing; its answers to the user are the orb's (web_orb.go).
func (c *core) nodeSays(id string) string {
	var ref string
	var at int64
	if c.store.db.QueryRow(`SELECT ref, time FROM attention WHERE node = ? AND (seen = 0 OR ref LIKE 'card:%') ORDER BY time DESC, ref DESC LIMIT 1`, id).Scan(&ref, &at) != nil {
		return ""
	}
	var text string
	if raw, ok := strings.CutPrefix(ref, "msg:"); ok { // its question: the whole message
		seq, _ := strconv.Atoi(raw)
		c.store.db.QueryRow(`SELECT text FROM messages WHERE seq = ? AND role = ?`, seq, roleBrain).Scan(&text)
	} else {
		if strings.HasPrefix(ref, refTask+":") {
			at -= 5 // it entered the queue just after what Eriphe said of it (fluxRead)
		}
		c.store.db.QueryRow(`SELECT text FROM messages WHERE node = ? AND role = ? AND answer_to = 0 AND time >= ? ORDER BY seq DESC LIMIT 1`, id, roleBrain, at).Scan(&text)
	}
	return truncate(strings.TrimSpace(text), answerMax)
}
