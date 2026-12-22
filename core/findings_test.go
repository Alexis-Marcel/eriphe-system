package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func hasTool(t *testing.T, cs *mcp.ClientSession, name string) bool {
	t.Helper()
	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(tools.Tools, func(x *mcp.Tool) bool { return x.Name == name })
}

// A run hands over what it found: the conductor gets it, once, and the
// user is shown and sent nothing by it.
func TestFoundReachesTheConductor(t *testing.T) {
	c, _, r := mailView(t)
	setBrain(c, &BrainConfig{Agent: "sonnet"})
	task, _ := c.store.task(r.Task)
	if hasTool(t, connectServer(t, c.taskNodesServer(task)), "found") {
		t.Fatal("offered on the graph, where nobody sorts")
	}
	if _, err := c.found(r, foundIn{Findings: []finding{{Title: "a", Text: "b", Weight: 3}}}); err == nil {
		t.Fatal("taken with no conductor")
	}
	c.store.set(espaceModeKey, modeFlux)
	c.store.db.Exec(`DELETE FROM arrivals`)
	if !hasTool(t, connectServer(t, c.taskNodesServer(task)), "found") {
		t.Fatal("not offered in Flux")
	}
	before := c.attentionOpen()
	in := foundIn{Findings: []finding{
		{Title: "Sam attend une date", Text: "« Tu es libre jeudi ? »", Weight: 3, Ref: "mail:m1"},
		{Title: "2 lettres à ranger", Text: "News, Offres", Weight: 1, Ref: "mails:tidy"}}}
	out, err := c.found(r, in)
	if err != nil || out["handed"] != 2 {
		t.Fatalf("%v %v", out, err)
	}
	list, _ := c.unreadArrivals()
	if len(list) != 2 || list[0].Kind != arrivalFinding || list[0].Ref != "mail:m1" || !strings.Contains(list[0].Text, "libre jeudi") {
		t.Fatalf("arrivals %+v", list)
	}
	if subjects, _ := c.subjectsOpen(); len(subjects) != 0 || len(c.attentionOpen()) != len(before) {
		t.Fatal("a run opened a subject or lit a node by itself")
	}
	in.Findings[0].Text = "« Tu es libre vendredi ? »" // it moved: told; the other did not
	if out, _ = c.found(r, in); out["handed"] != 1 || out["already_told"] != 1 {
		t.Fatalf("again: %v", out)
	}
	if done := endTurn(t, c, r.Task, "Trié."); done.State != skillRunDone {
		t.Fatalf("a run that found something is %s", done.State)
	}
}

// One finding of a bad form, and none is taken: the run calls again.
func TestFoundRefusals(t *testing.T) {
	c, _, r := mailView(t)
	setBrain(c, &BrainConfig{Agent: "sonnet"})
	c.store.set(espaceModeKey, modeFlux)
	c.store.db.Exec(`DELETE FROM arrivals`)
	good := finding{Title: "a", Text: "b", Weight: 2}
	for name, bad := range map[string]finding{
		"no text": {Title: "a", Weight: 2}, "urgent": {Title: "a", Text: "b", Weight: 5}, "weightless": {Title: "a", Text: "b"},
		"a card": {Title: "a", Text: "b", Weight: 2, Ref: "card:1"}, "bad ref": {Title: "a", Text: "b", Weight: 2, Ref: "mail"},
		"a group's ids": {Title: "a", Text: "b", Weight: 1, Ref: "mails:" + strings.Repeat("m123456789,", 30)},
		"long":          {Title: "a", Text: strings.Repeat("b", findingTextMax+1), Weight: 2},
	} {
		_, err := c.found(r, foundIn{Findings: []finding{good, bad}})
		if name == "a group's ids" && (err == nil || !strings.Contains(err.Error(), "too long")) {
			t.Errorf("%s: %v", name, err)
		}
		if err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	if list, _ := c.unreadArrivals(); len(list) != 0 {
		t.Fatalf("arrivals %+v", list)
	}
}

// A run is told of found only when somebody sorts what it hands over.
func TestFoundInstruction(t *testing.T) {
	if strings.Contains(skillVoice("fr", false), "with found") || !strings.Contains(skillVoice("fr", true), "with found") {
		t.Fatal("the instruction does not follow the display")
	}
}
