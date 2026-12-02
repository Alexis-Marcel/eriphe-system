package main

import (
	"context"
	"errors"

	"strings"
)

// Whoever launches receives (#865). A work's steps opened by a task
// (node_steps, node_open with steps, a replan of its own) are that task's:
// it sleeps once its turn ends (idle, no tokens, its container kept) and
// is woken by a message in its inbox for each exception of its steps and
// when the work ends; it settles them with its own node_settle and writes
// the bilan. The brain is not told of its turn's end while it waits: it
// hears of the task when the task is done. A work opened by the brain or
// a skill's code, or whose task is over, wakes the brain as before.

func workOpenerKey(parent string) string { return "work_opener:" + parent }

// noteWorkOpener remembers the task that opened a work's steps, the last
// one; none for the brain or code.
func (c *core) noteWorkOpener(parent string, by stepOpener) {
	if by.task != "" {
		c.store.set(workOpenerKey(parent), by.task)
	}
}

// workOpener is the task that opened a work's steps and still lives, to
// be woken; "" for none.
func (c *core) workOpener(parent string) string {
	id := c.store.get(workOpenerKey(parent))
	if id == "" {
		return ""
	}
	t, err := c.store.task(id)
	if err != nil || finished(t.State) || t.State == stateLost {
		return ""
	}
	return id
}

// wakeOpener hands text to the task that opened the work, as a message
// it reads when it wakes; taint is what the words carry, taken by the
// task as a read. False when no living task opened it.
func (c *core) wakeOpener(parent, text string, taint []string) bool {
	task := c.workOpener(parent)
	if task == "" {
		return false
	}
	for _, why := range taint {
		c.taskRead(task, why)
	}
	head, _ := c.nodeHead(parent)
	if err := c.store.addInbox(task, "message", map[string]any{"text": "[Tes étapes, " + head + "] " + text}); err != nil {
		return false
	}
	c.bump()
	return true
}

// workDoneWake tells the opener its work is done: every step accepted
// and, with a goal, checked by a fresh agent. The brain is not woken: the
// node's status says it, and the task's own end will.
func (c *core) workDoneWake(parent, how string) {
	c.wakeOpener(parent, how+" Écris le bilan dans ton nœud, puis finis ton tour.", nil)
}

// waitsForSteps tells a task that sleeps on a work it opened, still
// running: its turn's end is not the brain's to hear.
func (c *core) waitsForSteps(task string) bool {
	rows, err := c.store.db.Query(`SELECT key, value FROM kv WHERE key LIKE 'work_opener:%' AND value = ?`, task)
	if err != nil {
		return false
	}
	var parents []string
	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) == nil {
			parents = append(parents, strings.TrimPrefix(k, "work_opener:"))
		}
	}
	rows.Close()
	for _, p := range parents {
		if w, ok := c.work(p); ok && w.State != workDone && w.State != workStopped {
			return true
		}
	}
	return false
}

// taskSettle is node_settle as a task calls it: only on a work it opened.
func (c *core) taskSettle(ctx context.Context, w nodeWriter, in settleIn) (map[string]any, error) {
	id, step, outcome := strings.TrimSpace(in.ID), strings.TrimSpace(in.Step), strings.ToLower(strings.TrimSpace(in.Outcome))
	if id == "" {
		id = w.node
	}
	if c.store.get(workOpenerKey(id)) != w.task {
		return nil, errors.New("you settle only the steps you opened (node_steps): " + id + " is not your work")
	}
	if outcome == settleReplan {
		note, err := c.replan(ctx, id, step, strings.TrimSpace(in.Note), in.Steps, stepOpener{author: w.author, task: w.task, tainted: c.taskTaint(w.task)})
		return map[string]any{"note": note}, err
	}
	note, err := c.settleStep(ctx, id, step, outcome, in.Note)
	return map[string]any{"note": note}, err
}
