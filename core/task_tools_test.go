package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// aloneTask is a worker lent no tool at all.
func aloneTask(c *core, id string) {
	c.store.insertTask(&TaskRow{ID: id, Kind: "worker", Device: "box", Agent: "sonnet", Runtime: "claude-code", Prompt: "x", State: stateRunning})
}

func toolsFound(t *testing.T, c *core, in findToolsIn) []foundTool {
	t.Helper()
	out, err := c.findTools("t-1", in)
	if err != nil {
		t.Fatal(err)
	}
	found, _ := out["tools"].([]foundTool)
	return found
}

// A task finds the tools nobody lent it, those at Never left out.
func TestFindTools(t *testing.T) {
	c := newMailCore(t, "")
	aloneTask(c, "t-1")
	found := toolsFound(t, c, findToolsIn{Query: "search my messages"})
	if len(found) == 0 || found[0].Tool != "mail.search_messages" || found[0].Value != gridFree || found[0].Yours || found[0].Input == nil {
		t.Fatalf("found %+v", found)
	}
	if found := toolsFound(t, c, findToolsIn{Server: "mail"}); len(found) != 5 {
		t.Errorf("%d tools of the server", len(found))
	}
	out, err := c.findTools("t-1", findToolsIn{})
	if err != nil || !strings.Contains(fmt.Sprint(out["servers"]), "mail") {
		t.Errorf("the servers: %v, %v", out, err)
	}
	if _, err := c.findTools("t-1", findToolsIn{Server: "gone"}); err == nil {
		t.Error("a server that is none")
	}
	setLevel(t, c, "mail", accessReadOnly)
	for _, f := range toolsFound(t, c, findToolsIn{Server: "mail"}) {
		if f.Category != catRead {
			t.Errorf("%s is at Never", f.Tool)
		}
	}
}

// What is free goes at once, with no lend and no card.
func TestUseFreeTool(t *testing.T) {
	c := newMailCore(t, "")
	aloneTask(c, "t-1")
	out, _, err := c.useTool(context.Background(), "t-1", useToolIn{Tool: "mail.search_messages"})
	if err != nil || out["state"] != "done" {
		t.Fatalf("%v, %v", out, err)
	}
	if n := accessCards(t, c); n != 0 {
		t.Errorf("%d cards", n)
	}
	if _, _, err := c.useTool(context.Background(), "t-1", useToolIn{Tool: "mail.nothing"}); err == nil {
		t.Error("a tool that is none")
	}
	if _, _, err := c.useTool(context.Background(), "t-1", useToolIn{Tool: "mail.*"}); err == nil {
		t.Error("a glob")
	}
}

// On approval: one card for that very call, run by eriphe-core on the yes,
// and its result told to the task, which is not taken as done meanwhile.
func TestUseToolOnApproval(t *testing.T) {
	c := newMailCore(t, "")
	aloneTask(c, "t-1")
	in := useToolIn{Tool: "mail.move"}
	for range 2 {
		out, _, err := c.useTool(context.Background(), "t-1", in)
		if err != nil || out["state"] != "asked" {
			t.Fatalf("%v, %v", out, err)
		}
	}
	if n := accessCards(t, c); n != 1 {
		t.Fatalf("%d cards for one call", n)
	}
	if !c.asksPending("t-1") {
		t.Error("its turn's end would be taken for its end")
	}
	yesOn(t, c, "move", true)
	c.yeses.Wait()
	if got := toldNote(c, "t-1"); !strings.Contains(got, "mail.move was run") {
		t.Errorf("told %q", got)
	}
	if len(c.store.accessGrants("t-1")) != 0 {
		t.Error("one call's yes freed the tool")
	}
	// A no runs nothing and is told too.
	c.store.set(askerNoteKey("t-1"), "")
	if out, _, _ := c.useTool(context.Background(), "t-1", in); out["state"] != "asked" {
		t.Fatalf("the next call: %v", out)
	}
	yesOn(t, c, "move", false)
	if got := toldNote(c, "t-1"); !strings.Contains(got, "said no") {
		t.Errorf("told %q", got)
	}
}

// With a permission, or at Never, or held back.
func TestUseToolFollowsThePolicy(t *testing.T) {
	c := newMailCore(t, "")
	aloneTask(c, "t-1")
	ctx := context.Background()
	c.store.grantAccess("t-1", accessNeed{"mail", catChange, "", "move"})
	if out, _, err := c.useTool(ctx, "t-1", useToolIn{Tool: "mail.move"}); err != nil || out["state"] != "done" {
		t.Errorf("with its permission: %v, %v", out, err)
	}
	c.store.insertTask(&TaskRow{ID: "t-2", Kind: "worker", Device: "box", Agent: "sonnet", Runtime: "claude-code", Prompt: "x", State: stateRunning,
		Tools: "mail.search_messages", Resources: []ResourceRef{{Kind: resTool, Ref: "mail.search_messages", Hold: true}}})
	if _, _, err := c.useTool(ctx, "t-2", useToolIn{Tool: "mail.search_messages"}); err == nil {
		t.Error("what was held back went another way")
	}
	setLevel(t, c, "mail", accessReadOnly)
	if _, _, err := c.useTool(ctx, "t-1", useToolIn{Tool: "mail.move"}); err == nil {
		t.Error("a tool at Never went")
	}
}

// A run's call is kept for its card, as any of its calls.
func TestUseToolInARun(t *testing.T) {
	c := mailSkillCore(t)
	addTriggered(t, c, strings.Replace(sortSkill, "tools: [mail]\npermissions: [mail.move]\n", "", 1))
	task := skillRunTask(t, c, "mails")
	out, _, err := c.useTool(context.Background(), task.ID, useToolIn{Tool: "mail.send"})
	if err != nil || out["state"] != "asked" {
		t.Fatalf("%v, %v", out, err)
	}
	if n := len(c.asksWhere(`task_id = ? AND run != 0 AND batch != 0`, task.ID)); n != 1 {
		t.Errorf("%d calls kept for the run", n)
	}
}

// toldNote is what a task could not be told yet.
func toldNote(c *core, id string) string { return c.store.get(askerNoteKey(id)) }
