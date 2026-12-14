package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
)

// A worker task whose turn is over rests: idle, no tokens, its container and
// its agent's session kept, so that a correction finds an agent that knows
// what it read and did. The brain never stops it for being done: code
// closes it (restTick), once the user is done with the thing (its node set
// done) or after a rest. The node's page stays the reference: the session
// is a cache of it, and may be lost.

const (
	// restDone is how long a task that says it is done rests. The provider
	// keeps the session's cache an hour: past it, a turn writes it again
	// whole, about what a new task reading the page costs. On the owner's
	// install, 24 of 29 follow-ups came within 35 minutes.
	restDone = time.Hour
	// restAsking is the rest of a task that waits for an answer: it asked
	// something, has work left, or holds tools the user may release.
	restAsking = 72 * time.Hour
	// restPerDevice is how many done tasks rest on one machine at once:
	// each keeps a container (about 115 MB measured on Docker, a virtual
	// machine on a Mac). Past it, the one that rests for longest closes.
	restPerDevice = 5
	// longWork is the work after which the user hears that a task still
	// works, then at each doubling. It is told, never cut.
	longWork = 3 * time.Hour
)

// resting tells whether a worker task rests: idle, nothing on its way to
// it, and not held by anyone else (a skill's run, a step its opener
// judges, a final check, an opener that waits for its steps).
func (c *core) resting(t *TaskRow) bool {
	if t.Kind != "worker" || t.State != stateIdle || c.hasUndelivered(t.ID) || c.store.harness(t.ID).RetryAt > 0 {
		return false
	}
	if r := c.runOfTask(t.ID); r != nil && r.State == skillRunOpen {
		return false
	}
	if st, ok := c.stepOfTask(t.ID); ok && !st.over() {
		return false
	}
	if _, ok := c.workOfFinal(t.ID); ok {
		return false
	}
	return !c.waitsForSteps(t.ID) && !c.researching(t.ID)
}

// restFor is how long a resting task is kept, 0 for as long as it takes:
// one that has work left and a repository may have changes it did not
// commit, which its stop would lose (the device saves commits only).
func (c *core) restFor(t *TaskRow) time.Duration {
	held := slices.ContainsFunc(t.Resources, func(e ResourceRef) bool { return e.Hold })
	if proven(c.store.harness(t.ID).Receipt) && !held && c.leadNode(t.ID) == "" { // a lead waits for the user, whatever it says
		return restDone
	}
	if slices.ContainsFunc(t.Resources, func(e ResourceRef) bool { return e.Kind == resRepo && e.Access == accessWrite }) {
		return 0
	}
	return restAsking
}

// restingTasks are the worker tasks at rest, with the end of their last turn.
func (c *core) restingTasks() ([]*TaskRow, map[string]time.Time) {
	since := map[string]time.Time{}
	var out []*TaskRow
	for _, id := range c.store.column(`SELECT id FROM tasks WHERE kind = 'worker' AND state = ? AND desired = '`+desiredRunning+`'`, stateIdle) {
		t, err := c.store.task(id)
		if err != nil || !c.resting(t) {
			continue
		}
		since[id] = t.Updated
		var at int64
		if c.store.db.QueryRow(`SELECT time FROM events WHERE task_id = ? AND type = 'turn_end' ORDER BY seq DESC LIMIT 1`, id).Scan(&at) == nil && at > 0 {
			since[id] = time.Unix(at, 0)
		}
		out = append(out, t)
	}
	return out, since
}

// restTick closes the tasks that rested long enough, and the done ones too
// many on a machine. Closing is silent, unless work was kept on the device
// (stopByBrain). It runs every 15 seconds.
func (c *core) restTick(now time.Time) {
	tasks, since := c.restingTasks()
	slices.SortFunc(tasks, func(a, b *TaskRow) int { return since[b.ID].Compare(since[a.ID]) }) // the last to rest first
	done := map[string]int{}
	for _, t := range tasks {
		keep := c.restFor(t)
		if keep == restDone {
			done[t.Device]++
		}
		if keep > 0 && now.Sub(since[t.ID]) >= keep || keep == restDone && done[t.Device] > restPerDevice {
			c.closeRest(t)
		}
	}
}

func (c *core) closeRest(t *TaskRow) {
	log.Printf("task %s closed after its rest", t.ID)
	if err := c.stopByBrain(context.Background(), t.ID); err != nil {
		log.Printf("task %s: %v", t.ID, err)
	}
}

// closeNodeRests closes the tasks that rest in a node the user is done with.
func (c *core) closeNodeRests(node string) {
	c.dropLead(node)
	for _, id := range c.nodeTasks(node) {
		if t, err := c.store.task(id); err == nil && c.resting(t) {
			c.closeRest(t)
		}
	}
}

// taskHere is the task the brain launched in a node that can still take
// what comes next there: at work, or at rest with its session. nil for none.
func (c *core) taskHere(node string) *TaskRow {
	for _, id := range c.store.column(`SELECT t.id FROM tasks t JOIN task_nodes n ON n.task = t.id JOIN task_launches l ON l.task = t.id
		WHERE n.node = ? AND t.kind = 'worker' AND t.desired = '`+desiredRunning+`' AND t.state IN ('`+stateRunning+`', '`+stateWaitingPermission+`', '`+stateIdle+`')
		ORDER BY t.created DESC, t.rowid DESC`, node) {
		t, err := c.store.task(id)
		if err != nil || t.State == stateIdle && !c.deviceOnline(t.Device) {
			continue // its machine is off: its session is out of reach, the page is not
		}
		return t
	}
	return nil
}

// deviceOnline tells whether a machine answered last time it was asked.
func (c *core) deviceOnline(name string) bool {
	devices, err := c.store.devices()
	return err == nil && slices.ContainsFunc(devices, func(d DeviceRow) bool { return d.Name == name && d.Online })
}

// errTaskHere refuses a second task in a node where one can take the ask:
// a new agent would start again from the page alone.
func (c *core) errTaskHere(t *TaskRow) error {
	lent := []string{}
	for _, e := range t.Resources {
		lent = append(lent, e.String())
	}
	with := "nothing"
	if len(lent) > 0 {
		with = strings.Join(lent, ", ")
	}
	state := "is at work in this node"
	if t.State == stateIdle {
		state = "rests in this node, its session kept"
	}
	return fmt.Errorf("task %s « %s » %s: it knows what it read and did. Give it this with tell_task, in the user's words. "+
		"Only for another subject, or if it needs what it is not lent (it has: %s), run_task again with fresh: true", t.ID, t.label(), state, with)
}

// workedTime is how long a task's agent worked: the time it was running,
// neither the waits for an answer, a permission or a device nor its rests.
func (c *core) workedTime(t *TaskRow, now time.Time) time.Duration {
	rows, err := c.store.db.Query(`SELECT time, COALESCE(json_extract(data, '$.state'), '') FROM events WHERE task_id = ? AND type = 'state' ORDER BY seq`, t.ID)
	if err != nil {
		return 0
	}
	defer rows.Close()
	var total time.Duration
	var from int64
	for rows.Next() {
		var at int64
		var state string
		if rows.Scan(&at, &state) != nil {
			continue
		}
		switch {
		case state == stateRunning && from == 0:
			from = at
		case state != stateRunning && from > 0:
			total += time.Duration(max(0, at-from)) * time.Second
			from = 0
		}
	}
	if from > 0 && t.State == stateRunning {
		total += max(0, now.Sub(time.Unix(from, 0)))
	}
	return total
}

// tellLongWork tells the user, once at longWork then at each doubling, that
// a task, or a work cut in steps, still works: nothing is cut, they decide.
// A step's task counts in its work.
func (c *core) tellLongWork(now time.Time) {
	for _, id := range c.store.column(`SELECT id FROM tasks WHERE kind = 'worker' AND state = ?`, stateRunning) {
		t, err := c.store.task(id)
		if err != nil {
			continue
		}
		if _, ok := c.stepOfTask(id); !ok {
			c.tellLong("task:"+id, c.taskNode(id), taskTitle(t), c.workedTime(t, now), c.userLaunched(id))
		}
	}
	for _, parent := range c.store.column(`SELECT parent FROM node_works WHERE state = ?`, workRunning) {
		var worked time.Duration
		steps, _ := c.workSteps(parent)
		for _, st := range steps {
			if t, err := c.store.task(st.Task); err == nil {
				worked += c.workedTime(t, now)
			}
		}
		if c.nodes == nil {
			continue
		}
		if sum, err := c.nodes.Get(parent); err == nil {
			c.tellLong(nodeRef(parent), parent, truncate(sum.Title, 90), worked, true)
		}
	}
}

func (c *core) tellLong(ref, node, title string, worked time.Duration, asked bool) {
	mark := time.Duration(0)
	for m := longWork; m <= worked; m *= 2 {
		mark = m
	}
	key := "long_work_told:" + ref
	if mark == 0 || node == "" || c.store.get(key) == mark.String() {
		return
	}
	c.store.set(key, mark.String())
	words := inBothLangs("push.task.long", title, int(mark.Hours()))
	if _, err := c.signal(signalIn{Node: node, Ref: ref, Weight: weightProposal, Why: words[c.userLang()], Source: ref, Asked: asked, words: words}); err != nil {
		log.Printf("attention: %s: %v", ref, err)
	}
}
