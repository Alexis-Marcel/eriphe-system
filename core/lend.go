package main

// What a task is lent is what it may reach, not what it may do: the grid
// decides each call (access_grid.go).
//
// A tool may also be lent held back (a resource with hold): for work the
// user validates before it acts (analyse, report, then act on what they
// approved). The task sees it from the start, since its agent lists its
// tools once, but until the user approves its release on a card
// (access_card.go) a Free does not hold for it.

import (
	"fmt"
	"slices"
	"strings"
)

// heldTool tells whether a task's resources hold a tool back: lent held,
// and covered by no entry lent outright.
func heldTool(list []ResourceRef, server, tool string) bool {
	held := false
	for _, e := range list {
		if e.Kind != resTool || !grantAllows([]string{e.Ref}, server, tool) {
			continue
		}
		if !e.Hold {
			return false
		}
		held = true
	}
	return held
}

// turnFromUser tells whether the brain's turn going on was started by a
// message of mine, not one from a channel the user did not trust.
func (c *core) turnFromUser() bool {
	from, to := c.turn.span()
	if from == 0 {
		return false
	}
	rows, err := c.store.db.Query(`SELECT seq FROM messages WHERE role = ? AND seq BETWEEN ? AND ?`, roleUser, from, to)
	if err != nil {
		return false
	}
	var seqs []int
	for rows.Next() {
		var seq int
		if rows.Scan(&seq) == nil {
			seqs = append(seqs, seq)
		}
	}
	rows.Close()
	return slices.ContainsFunc(seqs, func(seq int) bool { return !c.fromUntrusted(seq) })
}

// turnGuest is the channel the user did not trust a message of the brain's
// turn came through, "" for none: anyone may have written it, so what it
// would change or start waits for the user's yes, whatever is free.
func (c *core) turnGuest() string {
	from, to := c.turn.span()
	if from == 0 {
		return ""
	}
	var why string
	c.store.db.QueryRow(`SELECT taint FROM messages WHERE role = ? AND seq BETWEEN ? AND ? AND taint LIKE ? ORDER BY seq DESC LIMIT 1`,
		roleUser, from, to, channelPrefix+"%").Scan(&why)
	return strings.TrimPrefix(why, channelPrefix)
}

// errGuest refuses what only the user may say to a task at work.
func (c *core) errGuest() error {
	if ch := c.turnGuest(); ch != "" {
		return fmt.Errorf("this turn's message came through %s, a channel %s did not trust: only they direct a task, from the workspace", ch, c.conf().User)
	}
	return nil
}
