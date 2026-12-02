package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// askBody is a body whose line asks the brain, in its author's words:
// written after an outside read too, its node marked external.
const askBody = "Une question.\n\n[Oui](ask:)\n"

// The brain and a task open nodes by one path (openNode): a work node,
// its body checked as their write, external when they are tainted, the
// brain's under the parent it names, a task's under its own node.
func TestOneNodeOpen(t *testing.T) {
	c := nodeCore(t)
	subject, err := c.nodes.Create(nodestore.New{Title: "Substack", Author: byBrain})
	if err != nil {
		t.Fatal(err)
	}
	sid := subject.Node.Meta.ID
	task, own := startInNode(t, c, runRequest{Title: "Style", Prompt: "Analyse le style.", Node: sid})

	// Clean, both open a work node with the same body.
	b := mustBrainNodes(t, c.core, "node_open", map[string]any{"description": "Un but.", "title": "Plan", "parent": sid, "body": askBody, "aside": true})
	k := mustNodes(t, c.core, task.ID, "node_open", map[string]any{"description": "Un but.", "title": "Pages", "body": askBody})
	for id, parent := range map[string]string{b["id"].(string): sid, k["id"].(string): own} {
		sum, _ := c.nodes.Get(id)
		if sum.Parent != parent || sum.External {
			t.Errorf("node %s: %+v", id, sum)
		}
	}

	// Tainted, both still ask in their own words, the node marked
	// external.
	c.turn.taint("web.fetch")
	c.store.set(taskTaintKey(task.ID), "external:mail")
	b = mustBrainNodes(t, c.core, "node_open", map[string]any{"description": "Un but.", "title": "Plan 2", "body": askBody, "aside": true})
	k = mustNodes(t, c.core, task.ID, "node_open", map[string]any{"description": "Un but.", "title": "Pages 2", "body": askBody})
	for _, id := range []string{b["id"].(string), k["id"].(string)} {
		d, _ := c.nodes.Read(id, 0)
		if text, ok := pageAsk(d.Node, 3, 0); !d.Node.Meta.External || !ok || text != "Oui" {
			t.Errorf("node %s: a tainted ask: %q %v\n%s", id, text, ok, d.Raw)
		}
	}

	// Tainted, what they open is external.
	b = mustBrainNodes(t, c.core, "node_open", map[string]any{"description": "Un but.", "title": "Plan 3", "aside": true})
	k = mustNodes(t, c.core, task.ID, "node_open", map[string]any{"description": "Un but.", "title": "Pages 3"})
	for _, id := range []string{b["id"].(string), k["id"].(string)} {
		if sum, _ := c.nodes.Get(id); !sum.External {
			t.Errorf("node %s opened tainted is not external", id)
		}
	}
}

// run_task with no node works in the turn's node, a node of the user's,
// and opens none; at the home, it opens its own at the top; when the
// turn's node is archived, at the top too.
func TestRunTaskInTurnNode(t *testing.T) {
	c := nodeCore(t)
	ctx := context.Background()
	run := func() (string, nodestore.Summary) {
		t.Helper()
		out, err := c.brainRunTask(ctx, launchRequest{Title: "Recherche", Ask: "Cherche."})
		if err != nil {
			t.Fatal(err)
		}
		sum, err := c.nodes.Get(out["node"].(string))
		if err != nil {
			t.Fatal(err)
		}
		return out["task"].(string), sum
	}
	if _, sum := run(); sum.Parent != "" || sum.Title != "Recherche" {
		t.Errorf("at the home: %q under %q", sum.Title, sum.Parent)
	}
	d, err := c.nodes.Create(nodestore.New{Title: "Vacances", Author: byBrain})
	if err != nil {
		t.Fatal(err)
	}
	id := d.Node.Meta.ID
	before, _ := c.nodes.Children(id)
	c.turnNode(id)
	task, sum := run()
	if sum.ID != id {
		t.Errorf("in the turn's node: works in %s %q", sum.ID, sum.Title)
	}
	if after, _ := c.nodes.Children(id); len(after) != len(before) {
		t.Errorf("a node opened under the turn's: %d children, were %d", len(after), len(before))
	}
	if !slices.Contains(c.nodeTasks(id), task) {
		t.Errorf("tasks of the node %v, want %s", c.nodeTasks(id), task)
	} else if tk, _ := c.store.task(task); tk.About != nodeRef(id) {
		t.Errorf("about %q", tk.About)
	}
	if err := c.nodes.Archive(id, byUser); err != nil {
		t.Fatal(err)
	}
	if _, sum := run(); sum.Parent != "" || sum.ID == id {
		t.Errorf("an archived turn's node: %s under %q", sum.ID, sum.Parent)
	}
}

// node_set moves a node under another, or to the top, never under itself
// nor below it, never a step; node_read gives the nodes that link it.
func TestBrainNodeReparentAndBacklinks(t *testing.T) {
	c := graphCore(t)
	home := mustBrainNodes(t, c, "node_open", map[string]any{"description": "Un but.", "title": "Maison", "aside": true})["id"].(string)
	works := mustBrainNodes(t, c, "node_open", map[string]any{"description": "Un but.", "title": "Travaux", "parent": home, "aside": true})["id"].(string)
	quote := mustBrainNodes(t, c, "node_open", map[string]any{"description": "Un but.", "title": "Devis", "aside": true, "body": "Pour [[Travaux]]."})["id"].(string)

	if _, msg := brainNodes(t, c, "node_set", map[string]any{"id": home, "parent": works}); !strings.Contains(msg, "under itself") {
		t.Errorf("a cycle: %q", msg)
	}
	out := mustBrainNodes(t, c, "node_set", map[string]any{"id": quote, "parent": works})
	if out["parent"] != works {
		t.Errorf("moved %v", out)
	}
	if sum, _ := c.nodes.Get(quote); sum.Parent != works {
		t.Errorf("under %q", sum.Parent)
	}
	mustBrainNodes(t, c, "node_set", map[string]any{"id": works, "parent": ""})
	if sum, _ := c.nodes.Get(works); sum.Parent != "" {
		t.Errorf("to the top: under %q", sum.Parent)
	}

	read := mustBrainNodes(t, c, "node_read", map[string]any{"id": works})
	back, _ := read["backlinks"].([]any)
	if len(back) != 1 || back[0].(map[string]any)["id"] != quote {
		t.Errorf("backlinks %v", read["backlinks"])
	}

	work := workNode(t, c, "")
	ids, err := c.openSteps(context.Background(), work, []stepSpec{{Key: "a", Title: "A", Prompt: "Fais A."}}, 0, stepOpener{author: byBrain})
	if err != nil {
		t.Fatal(err)
	}
	if _, msg := brainNodes(t, c, "node_set", map[string]any{"id": ids["a"], "parent": ""}); !strings.Contains(msg, "step stays") {
		t.Errorf("a step moved: %q", msg)
	}
}
