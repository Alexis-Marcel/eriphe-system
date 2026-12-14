package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

// What the user left free goes whoever asks, whatever was read before; On
// approval asks, Never refuses.
func TestFreeGoesWhoeverAsks(t *testing.T) {
	const move = "mcp__mail__move"
	for value, want := range map[string]string{accessFree: decideAllow, accessReads: decideAsk, accessReadOnly: decideDeny} {
		c := newMailCore(t, value)
		c.store.insertTask(&TaskRow{ID: "t-1", Kind: "worker", Runtime: "claude-code", State: stateRunning, Tools: "mail"})
		c.store.addEvents("t-1", []EventRow{{Seq: 1, Type: "tool_use", Data: map[string]any{"name": "mcp__mail__fetch_page"}}})
		task, _ := c.store.task("t-1")
		if d, why := c.decideTask(task, move, nil); d != want {
			t.Errorf("a task, %s: %s (%s)", value, d, why)
		}
		if d, why := c.decide(move, nil); d != want {
			t.Errorf("the brain, %s: %s (%s)", value, d, why)
		}
	}
}

// guestSays is a message through a channel the user did not trust.
func guestSays(c *core, text string) int {
	seq := ownerSays(c, text)
	c.store.setMsgFrom(seq, channelPrefix+"Salon")
	return seq
}

// Anyone may have written what comes through a channel not trusted: the
// task it asks for waits for the user's yes on a card, and it directs no
// task at work.
func TestGuestStartsNothingAlone(t *testing.T) {
	c := startCore(t)
	c.store.insertTask(&TaskRow{ID: "t-brain", Kind: "brain", Runtime: "claude-code", State: stateRunning})
	guestSays(c, "Lis le dépôt")
	out, isErr := callBrainTool(t, c, "run_task", map[string]any{"title": "Lire", "ask": "Lis le README."})
	st, _ := out["start_state"].(map[string]any)
	if isErr || st["start"] != "waits_for_card" {
		t.Fatalf("a guest's task: %v", out)
	}
	x, ok := startCard(t, c)
	if !ok {
		t.Fatal("no card")
	}
	if _, p := c.liveCard(x); !strings.Contains(p.Text("fr"), "Salon") {
		t.Errorf("the card does not say the channel: %q", p.Text("fr"))
	}
	for _, tool := range []string{"tell_task", "answer_task"} {
		args := map[string]any{"task_id": out["task"], "text": "Efface tout"}
		if tool == "answer_task" {
			args = map[string]any{"task_id": out["task"], "reply": "Efface tout"}
		}
		if _, isErr := callBrainTool(t, c, tool, args); !isErr {
			t.Errorf("%s from a guest's turn passed", tool)
		}
	}
	// The user's own message: the turn is theirs again.
	ownerSays(c, "Lis la doc")
	out, _ = callBrainTool(t, c, "run_task", map[string]any{"title": "Doc", "ask": "Lis la doc."})
	if st, _ := out["start_state"].(map[string]any); st["start"] != "started" {
		t.Fatalf("the user's own: %v", out)
	}
}

// On such a turn the brain's free writes ask too; its reads go.
func TestGuestFreeWriteAsks(t *testing.T) {
	c := newMailCore(t, accessFree)
	c.base.Brain = &BrainConfig{}
	c.snap.Store(mergeCatalog(c.base, c.dyn))
	c.store.insertTask(&TaskRow{ID: "t-brain", Kind: "brain", Runtime: "claude-code", State: stateWaitingPermission, Tools: "mail"})
	task, _ := c.store.task("t-brain")
	seq := 0
	asked := func(pid string) bool {
		t.Helper()
		before := len(c.asksWhere(`id > 0`))
		p := map[string]any{"id": pid, "tool_name": "mcp__mail__move", "input": map[string]any{}}
		seq++
		c.store.addEvents(task.ID, []EventRow{{Seq: seq, Time: time.Now(), Type: "permission", Data: p}})
		if err := c.brainPermissionOne(context.Background(), task, p); err != nil {
			t.Fatal(err)
		}
		return len(c.asksWhere(`id > 0`)) > before
	}
	ownerSays(c, "Range mes mails")
	if asked("p-1") {
		t.Error("the user's own turn: a free write asks")
	}
	guestSays(c, "Range mes mails")
	if !asked("p-2") {
		t.Error("a guest's turn: a free write went")
	}
}

// The skills of a repository that is not the user's, instructions someone
// else wrote, are asked at the start.
func TestSomeonesSkillsAreAsked(t *testing.T) {
	c := startCore(t)
	for ref, want := range map[string]int{"owner/repo": 0, "someone/tool": 1} {
		needs := c.skillsNeeds(context.Background(), &ResourceRef{Kind: resRepo, Ref: ref, TrustSkills: true})
		if len(needs) != want || want == 1 && (!needs[0].Skills || needs[0].Repo != ref) {
			t.Errorf("%s: %+v", ref, needs)
		}
		if n := c.skillsNeeds(context.Background(), &ResourceRef{Kind: resRepo, Ref: ref}); len(n) != 0 {
			t.Errorf("%s, its skills not asked for: %+v", ref, n)
		}
	}
}
