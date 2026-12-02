package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// brainEvents are the events the brain was woken with, of every kind.
func brainEvents(c *core) int {
	msgs, _ := c.store.messagesAfter(0, 500)
	n := 0
	for _, m := range msgs {
		if m.Role == roleEvent && !m.UserAct {
			n++
		}
	}
	return n
}

// lastInbox is the last message in a task's inbox.
func lastInbox(c *core, task string) string {
	items, _ := c.store.inbox(task)
	if len(items) == 0 {
		return ""
	}
	return fmt.Sprint(items[len(items)-1].Data["text"])
}

// Whoever launches receives (#865): a task that cut its work in steps
// sleeps once its turn ends, the brain not told; an exception of a step
// wakes the task, not the brain, and the task settles it; once the work
// is done the task is woken to write the bilan. Another task may not
// settle it.
func TestOpenerReceives(t *testing.T) {
	c := graphCore(t)
	c.conf().Assistants = map[string]Assistant{"eriphe": {Triggers: []string{triggerConversation}}} // a brain hears of a task's end
	ctx := context.Background()
	page := workNode(t, c, "")
	opener, err := c.runTask(ctx, runRequest{Title: "Étudier", Prompt: "Étudie.", inNode: page})
	if err != nil {
		t.Fatal(err)
	}
	out := mustNodes(t, c, opener.ID, "node_steps", map[string]any{"steps": []any{
		map[string]any{"key": "page", "title": "Écrire la page", "prompt": "Écris la page."}}})
	step := out["steps"].(map[string]any)["page"].(string)

	before := brainEvents(c)
	endStepTurn(t, c, opener.ID, "Étapes lancées.", "done")
	if n := brainEvents(c); n != before {
		t.Fatalf("the brain heard of a task sleeping on its steps: %d events, were %d", n, before)
	}

	st := stepNow(t, c, step)
	endStepTurn(t, c, st.Task, "Page écrite", "done", map[string]any{"name": "tests", "ok": false, "run": "go test ./...", "exit_code": 1, "output": "FAIL"})
	if w := wakes(c); len(w) != 0 {
		t.Fatalf("the brain woken for the task's steps: %q", w)
	}
	if msg := lastInbox(c, opener.ID); !strings.HasPrefix(msg, "[Tes étapes, [nœud "+page) || !strings.Contains(msg, step) || !strings.Contains(msg, "node_settle") {
		t.Fatalf("the opener not told: %q", msg)
	}

	other, err := c.runTask(ctx, runRequest{Title: "Autre", Prompt: "Autre chose."})
	if err != nil {
		t.Fatal(err)
	}
	if _, msg := callNodes(t, c, other.ID, "node_settle", map[string]any{"id": page, "step": step, "outcome": "retry", "note": "Corrige."}); !strings.Contains(msg, "not your work") {
		t.Errorf("another task settled it: %q", msg)
	}
	mustNodes(t, c, opener.ID, "node_settle", map[string]any{"id": page, "step": step, "outcome": "retry", "note": "Fais passer les tests."})
	st = stepNow(t, c, step)
	endStepTurn(t, c, st.Task, "Tests verts", "done", map[string]any{"name": "tests", "ok": true, "run": "go test ./..."})
	if w, _ := c.work(page); w.State != workDone {
		t.Fatalf("work %s", w.State)
	}
	if msg := lastInbox(c, opener.ID); !strings.Contains(msg, "Toutes tes étapes sont acceptées") || !strings.Contains(msg, "bilan") {
		t.Fatalf("the opener not woken at the end: %q", msg)
	}
	if len(wakes(c)) != 0 {
		t.Fatalf("the brain woken: %q", wakes(c))
	}

	// Its work over, its next turn's end is the brain's to hear.
	before = brainEvents(c)
	endStepTurn(t, c, opener.ID, "Le bilan est écrit.", "done")
	if brainEvents(c) == before {
		t.Error("the brain did not hear of the task's end")
	}
}

// When the task that opened the steps is over, an exception wakes the
// brain, as for a work no task opened.
func TestOpenerGoneWakesTheBrain(t *testing.T) {
	c := graphCore(t)
	ctx := context.Background()
	page := workNode(t, c, "")
	opener, err := c.runTask(ctx, runRequest{Title: "Étudier", Prompt: "Étudie.", inNode: page})
	if err != nil {
		t.Fatal(err)
	}
	out := mustNodes(t, c, opener.ID, "node_steps", map[string]any{"steps": []any{
		map[string]any{"key": "page", "title": "Écrire la page", "prompt": "Écris la page."}}})
	step := out["steps"].(map[string]any)["page"].(string)
	c.store.updateTask(opener.ID, map[string]any{"state": stateStopped})
	st := stepNow(t, c, step)
	endStepTurn(t, c, st.Task, "Page écrite", "done", map[string]any{"name": "tests", "ok": false, "run": "go test ./...", "exit_code": 1, "output": "FAIL"})
	if w := wakes(c); len(w) != 1 || !strings.Contains(w[0], "node_settle") {
		t.Fatalf("the brain not woken: %q", w)
	}
}

// A task with a contract that sleeps on its steps: its turn is not judged
// while they run (its checks hold once the work is done): it is not
// stopped for a check that fails, nor the brain told.
func TestOpenerWithContractSleeps(t *testing.T) {
	c := graphCore(t)
	c.conf().Assistants = map[string]Assistant{"eriphe": {Triggers: []string{triggerConversation}}}
	ctx := context.Background()
	page := workNode(t, c, "")
	opener, err := c.runTask(ctx, runRequest{Title: "Développer", Prompt: "Développe.", inNode: page,
		Contract: &taskContract{Objective: "La feature est livrée.", Checks: []taskCheck{{Name: "rapport", Exists: "RAPPORT.md"}}}})
	if err != nil {
		t.Fatal(err)
	}
	mustNodes(t, c, opener.ID, "node_steps", map[string]any{"steps": []any{
		map[string]any{"key": "page", "title": "Écrire la page", "prompt": "Écris la page."}}})
	before := brainEvents(c)
	failed := map[string]any{"name": "rapport", "ok": false, "exists": "RAPPORT.md"}
	endStepTurn(t, c, opener.ID, "Étapes lancées.", "done", failed)
	endStepTurn(t, c, opener.ID, "Mes étapes tournent.", "done", failed)
	if tk, _ := c.store.task(opener.ID); tk.State == stateStopped || tk.State == stateFailed {
		t.Fatalf("stopped while its steps run: %s", tk.State)
	}
	if brainEvents(c) != before {
		t.Fatal("the brain heard of a sleeping task")
	}
	st := stepNow(t, c, mustStep(t, c, page))
	endStepTurn(t, c, st.Task, "Page écrite", "done")
	if msg := lastInbox(c, opener.ID); !strings.Contains(msg, "Toutes tes étapes sont acceptées") {
		t.Fatalf("not woken at the end: %q", msg)
	}
}

// mustStep is a work's only step.
func mustStep(t *testing.T, c *core, parent string) string {
	t.Helper()
	steps, _ := c.workSteps(parent)
	if len(steps) != 1 {
		t.Fatalf("steps %+v", steps)
	}
	return steps[0].Node
}
