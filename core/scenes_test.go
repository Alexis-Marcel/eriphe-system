package main

import (
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

func sceneText(t *testing.T, c *core, id int64) sceneView {
	t.Helper()
	s, err := c.subject(id)
	if err != nil {
		t.Fatal(err)
	}
	return c.scene(s)
}

func dueIDs(t *testing.T, c *core) []int64 {
	t.Helper()
	due, err := c.scenesDue()
	if err != nil {
		t.Fatal(err)
	}
	return subjectIDs(due)
}

// deliverScenesOnce is one turn of the composer; what it was given, "" for none.
func deliverScenesOnce(t *testing.T, c *core) string {
	t.Helper()
	before, _ := c.store.inbox("p-1")
	task, _ := c.store.task("p-1")
	started, err := c.deliverScenes(t.Context(), c.conf().Assistants[composerAssistant], task)
	if err != nil {
		t.Fatal(err)
	}
	if !started {
		return ""
	}
	items, _ := c.store.inbox("p-1")
	c.store.updateTask("p-1", map[string]any{"state": stateIdle})
	if len(items) != len(before)+1 {
		t.Fatalf("%d messages", len(items)-len(before))
	}
	text, _ := items[len(items)-1].Data["text"].(string)
	return text
}

func sceneCore(t *testing.T) *core {
	t.Helper()
	c := conductorCore(t, at(t, "2026-11-04", "23:30"))
	c.store.insertTask(&TaskRow{ID: "p-1", Kind: assistantRoleComposer, Device: "nas", Runtime: "claude-code", State: stateIdle})
	return c
}

// Every subject without a scene is given in one turn, in order, with what
// it is shown from; one made is not given again; its scene goes when what
// it says changes, not when only its place does.
func TestScenesAreMadeAhead(t *testing.T) {
	c := sceneCore(t)
	a := mustSubject(t, c, "a", 4)
	n := workNode(t, c, "")
	if _, err := c.nodes.Create(nodestore.New{Title: "A lock seen from the front", Description: "green", Parent: n, Author: byUser}); err != nil {
		t.Fatal(err)
	}
	b, err := c.openSubject(subjectRow{Title: "b", Weight: 3, Show: "the lock", Material: "it is green", Node: n, Refs: []string{"card:7"}, Author: byKeeper})
	if err != nil {
		t.Fatal(err)
	}
	text := deliverScenesOnce(t, c)
	if i, j := strings.Index(text, ": a\n"), strings.Index(text, ": b\n"); i < 0 || j < i {
		t.Fatalf("not both, in order:\n%s", text)
	}
	for _, want := range []string{"it is green", "ne le recopie pas"} {
		if !strings.Contains(text, want) {
			t.Errorf("not told %q", want)
		}
	}
	if err := c.writeScene(a.ID, "**A**"); err != nil {
		t.Fatal(err)
	}
	if err := c.writeScene(b.ID, "The lock."); err != nil {
		t.Fatal(err)
	}
	if v := sceneText(t, c, b.ID); !v.Ready || v.Body != "The lock." || len(v.Cards) != 1 {
		t.Fatalf("scene %+v", v)
	}
	if deliverScenesOnce(t, c) != "" {
		t.Error("made again for nothing")
	}
	c.orderSubjects([]int64{b.ID, a.ID})
	c.decideSubject(a.ID, decideLater, "tomorrow")
	if ids := dueIDs(t, c); len(ids) != 0 {
		t.Errorf("due for a place: %v", ids)
	}
	now, _ := c.subject(b.ID)
	c.editSubject(b.ID, now.Rev, subjectEdit{Show: ptr("the lock, repainted")})
	if v := sceneText(t, c, b.ID); v.Ready {
		t.Error("an old scene is shown for new words")
	}
	if ids := dueIDs(t, c); len(ids) != 1 || ids[0] != b.ID {
		t.Errorf("due %v", ids)
	}
}

// A scene only shows, and one of a subject that changed meanwhile is not kept.
func TestSceneRefused(t *testing.T) {
	c := sceneCore(t)
	s := mustSubject(t, c, "a", 3)
	deliverScenesOnce(t, c)
	for _, bad := range []string{"", "ok? [Yes](ask:yes)", "[Send](do:mail/send)", "[x](card:7)", strings.Repeat("a", sceneMax+1)} {
		if c.writeScene(s.ID, bad) == nil {
			t.Errorf("kept %.20q", bad)
		}
	}
	if err := c.writeScene(s.ID, "See [the site](https://example.org)."); err != nil {
		t.Errorf("a plain link: %v", err)
	}
	c.editSubject(s.ID, s.Rev, subjectEdit{Title: ptr("a2")})
	if c.writeScene(s.ID, "late") == nil {
		t.Error("kept for a subject that changed")
	}
}

// A subject whose scene does not come is given twice, then goes as it is.
func TestSceneFailsReadable(t *testing.T) {
	c := sceneCore(t)
	s, _ := c.openSubject(subjectRow{Title: "a", Weight: 3, Show: "the bill", Material: "84 €\n[Pay](do:pay)", Author: byKeeper})
	for i := range sceneTries {
		if deliverScenesOnce(t, c) == "" {
			t.Fatalf("turn %d: not given", i)
		}
	}
	if deliverScenesOnce(t, c) != "" {
		t.Error("given for ever")
	}
	v := sceneText(t, c, s.ID)
	if v.Ready || !strings.Contains(v.Body, "the bill") || !strings.Contains(v.Body, "> 84 €") {
		t.Errorf("not readable: %+v", v)
	}
	if sceneActs.MatchString(v.Body) {
		t.Error("someone's words act in the scene")
	}
}

// The user has what they see changed: the scene in front stays until the
// new one is made.
func TestSceneInFrontStaysUntilTheNew(t *testing.T) {
	c := sceneCore(t)
	s := mustSubject(t, c, "a", 3)
	deliverScenesOnce(t, c)
	c.writeScene(s.ID, "first")
	c.bringSubject(s.ID)
	c.editSubject(s.ID, s.Rev, subjectEdit{Show: ptr("new")})
	if len(dueIDs(t, c)) != 0 {
		t.Error("made again while they read it")
	}
	c.userSpoke()
	if deliverScenesOnce(t, c) == "" {
		t.Fatal("not made again")
	}
	if v := sceneText(t, c, s.ID); v.Body != "first" {
		t.Errorf("shown %+v", v)
	}
	c.writeScene(s.ID, "second")
	if v := sceneText(t, c, s.ID); v.Body != "second" {
		t.Errorf("shown %+v", v)
	}
}

// The composer runs on a Sonnet of the brain's account, else as the brain.
func TestLightAgent(t *testing.T) {
	m := &Config{Agents: map[string]Agent{
		"big": {Provider: "p", Runtime: "claude-code", Model: "opus"}, "other": {Provider: "q", Runtime: "claude-code", Model: "sonnet"},
		"small": {Provider: "p", Runtime: "claude-code", Model: "claude-sonnet"}}}
	if got := lightAgent(m, "big"); got != "small" {
		t.Errorf("got %s", got)
	}
	delete(m.Agents, "small")
	if got := lightAgent(m, "big"); got != "big" {
		t.Errorf("got %s", got)
	}
}
