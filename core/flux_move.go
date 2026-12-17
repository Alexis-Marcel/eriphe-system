package main

import (
	"errors"
	"fmt"
	"strings"
)

// flux_move: in Flux, Eriphe decides from the user's words when the subject
// in front leaves the screen. There is no button for it: a message said to
// a subject does not mean it is settled, only its reader can tell.

type fluxMoveIn struct {
	Do   string `json:"do" jsonschema:"next: this subject needs nothing more of the user now, bring the next one; later: put it after the others"`
	Node string `json:"node,omitempty" jsonschema:"the subject's node id, when it is not the one the user's message was said to"`
}

// fluxMove is flux_move: what waited on the subject is answered (next) or
// put after the rest (later), and the user's screen goes on. A card or a
// permission keeps waiting for its own yes or no, after the rest. Said with
// no subject in front, next brings the first one, later puts off all that
// waits, so that nothing comes by itself.
func (c *core) fluxMove(in fluxMoveIn) (map[string]any, error) {
	if !c.flux() {
		return nil, errors.New("the workspace is not in Flux: there is no subject in front to move on from")
	}
	if !c.turnAnswersUser() {
		return nil, errors.New("only in answer to the user: what they read never leaves by itself")
	}
	do := strings.ToLower(strings.TrimSpace(in.Do))
	if do != "next" && do != "later" {
		return nil, errors.New("do is next or later")
	}
	id := strings.TrimSpace(in.Node)
	if id == "" && !c.turn.answersAtHome() {
		id = c.turn.talkNode()
	}
	if id == "" {
		if front := c.view().Talk; front != "" {
			return nil, fmt.Errorf("said at the home, while node %s is in front: name the subject in node", front)
		}
		if do == "later" {
			for _, it := range c.attentionOpen() {
				c.nodePutOff(it.Node)
			}
			return map[string]any{"note": "All that waits is put off: nothing comes by itself."}, nil
		}
		c.fluxLeaves(nodeShown{By: byBrain, Leave: true})
		return map[string]any{"note": "The first subject comes in front once you answered."}, nil
	}
	if _, err := c.brainNode(id); err != nil {
		return nil, err
	}
	if do == "next" {
		c.nodeAnswered(id)
	}
	c.nodePutOff(id)                                            // what is left on it: a card, a permission
	c.fluxLeaves(nodeShown{Node: id, By: byBrain, Leave: true}) // at the turn's end, its answer read (flux_turn.go)
	return map[string]any{"note": "Now answer the user: one sentence that says what you understood and did. They read it on this subject, then the next one comes."}, nil
}
