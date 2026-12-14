package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Telling a task at work. A new direction of the user's on work a task is
// doing goes to that task, which takes it at its next step, instead of a
// stop and a new task, or a wait for its end: the brain's tell_task, and a
// task's node_tell to the steps it opened. The message goes to the task's
// inbox marked "now"; its device hands it to the agent during its turn
// when the agent's harness takes one (Steer: Claude Code), and the turn ends
// once the agent has done with it (device/runtime_claude.go); an older
// device, which would hold it until the turn's end, is not sent one. An
// idle task takes it as its next turn, as an answer.

// tellMax is a told message's length at most.
const tellMax = launchAskMax

// The lines the agent reads before the words it is told.
const (
	tellFromEriphe = "[New direction while you work, from Eriphe] "
	// tellAfterRest opens what comes to a task at rest: its node may have
	// been written since its last turn.
	tellAfterRest  = "[From Eriphe, on the work you did. Read your node again first: it may have changed since] "
	tellFromOpener = "[New direction while you work, from the task that opened your step] "
)

// tellTask hands text to task id while it works; head is who it comes from.
// It answers what becomes of it.
func (c *core) tellTask(ctx context.Context, id, head, text string) (string, error) {
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return "", errors.New("text is empty: say what changes")
	case len([]rune(text)) > tellMax:
		return "", fmt.Errorf("a message is %d characters at most", tellMax)
	}
	t, err := c.store.task(id)
	if err != nil {
		return "", err
	}
	switch {
	case finished(t.State):
		return "", fmt.Errorf("the task is %s: launch a new one for this", t.State)
	case t.State == stateIdle:
		// Its turn is over: the words are its next turn.
		if head == tellFromEriphe {
			head = tellAfterRest
		}
		return c.answer(ctx, id, "", head+text, nil, byBrain)
	case !harnessOf(t.Runtime).Steer:
		return "", fmt.Errorf("its agent (%s) reads a message only at the end of its turn: wait for it, or stop it and launch a new task", t.Runtime)
	case t.Device != "" && !c.deviceTellsAtWork(t.Device):
		return "", fmt.Errorf("its machine (%s) runs an older eriphe-device, which hands a message only at the end of a turn: wait for it, or update the machine", t.Device)
	}
	if err := c.store.addInbox(id, "message", map[string]any{"text": head + text, "now": true}); err != nil {
		return "", err
	}
	c.bump()
	if t.State == statePending {
		return "told: it reads it once it has started", nil
	}
	return "told: it reads it at its next step, and goes on with it", nil
}

// tellStep is node_tell: a task tells a step of a work it opened.
func (c *core) tellStep(ctx context.Context, w nodeWriter, step, text string) (string, error) {
	st, ok := c.nodeStep(strings.TrimSpace(step))
	if !ok {
		return "", fmt.Errorf("node %s is no step", step)
	}
	if c.store.get(workOpenerKey(st.Parent)) != w.task {
		return "", errors.New("you tell only the steps you opened (node_steps): " + st.Node + " is not one of them")
	}
	if st.Task == "" || st.over() {
		return "", fmt.Errorf("step %s is %s: no agent works on it", st.Node, st.Status)
	}
	if t, err := c.store.task(st.Task); err == nil && t.State == stateIdle {
		// Its turn is over: Eriphe judges it on its proof, a change goes
		// through node_settle (a retry, counted).
		return "", fmt.Errorf("step %s has ended its turn: if it needs a change, node_settle retry with what to change", st.Node)
	}
	res, err := c.tellTask(ctx, st.Task, tellFromOpener, text)
	if err != nil {
		return "", err
	}
	taint := c.writeTaint(w.task)
	if taint != "" {
		c.taskRead(st.Task, "task:"+w.task) // its words may carry someone else's
	}
	c.traceTask(st.Task, w.author, fmt.Sprintf(tr(c.userLang(), "tasknode.told"), strings.TrimSpace(text)), taint)
	return res, nil
}

// deviceTellsAtWork tells whether a device hands a message to an agent at
// work, by what it last reported.
func (c *core) deviceTellsAtWork(name string) bool {
	devices, err := c.store.devices()
	if err != nil {
		return false
	}
	for _, n := range devices {
		if n.Name == name {
			return parseInfo(n).TellsAtWork
		}
	}
	return false
}
