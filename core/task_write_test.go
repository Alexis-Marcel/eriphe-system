package main

import (
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// rewrite writes a node's body as author, as the brain or the user do.
func rewrite(t *testing.T, c *core, id, author, body string) {
	t.Helper()
	d, err := c.nodes.Read(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.nodes.Change(id, d.Version.Hash, author, func(n *nodefile.Node) error { return n.AuthorBody(body) }); err != nil {
		t.Fatal(err)
	}
}

// appendAs is node_append on node id as task: its error's text.
func appendAs(t *testing.T, c *core, task, id string) string {
	t.Helper()
	_, err := callNodes(t, c, task, "node_append", map[string]any{"id": id, "text": "Ajouté par la tâche."})
	return err
}

// A task writes and links any node of the graph (#866): a person's card
// elsewhere, a node it opens under another subject; never an archived one,
// nor on a version that changed since.
func TestTaskWritesAnywhere(t *testing.T) {
	c := nodeCore(t)
	team := mustNode(t, c.core, nodestore.New{Title: "Équipe GetOut", Author: byBrain})
	people := mustNode(t, c.core, nodestore.New{Title: "Mon entourage", Author: byUser})
	card := mustNode(t, c.core, nodestore.New{Title: "Alexandre", Parent: people, Body: "Un ami.\n", Author: byUser})
	task, _ := startInNode(t, c, runRequest{Title: "Équipe", Prompt: "Mets l'équipe à jour.", inNode: team})
	mustNodes(t, c.core, task.ID, "node_append", map[string]any{"id": card, "text": "Travaille chez GetOut : [[Équipe GetOut]]."})
	if back, _ := c.nodes.Backlinks(team); len(back) != 1 || back[0].ID != card {
		t.Fatalf("the card does not link the team: %+v", back)
	}
	if d, _ := c.nodes.Read(card, 0); d.Version.Author != "task:"+task.ID || !strings.Contains(d.Node.Text(), "Un ami.") {
		t.Fatalf("the card, by %s:\n%s", d.Version.Author, d.Raw)
	}
	kid := mustNodes(t, c.core, task.ID, "node_open", map[string]any{"parent": people, "title": "Noé", "description": "Noé.", "body": "Associé chez GetOut."})
	if sum, _ := c.nodes.Get(kid["id"].(string)); sum.Parent != people {
		t.Fatalf("opened under %q", sum.Parent)
	}
	read := mustNodes(t, c.core, task.ID, "node_read", map[string]any{"id": people})
	mustNodes(t, c.core, task.ID, "node_append", map[string]any{"id": people, "text": "Ajouté."})
	if _, err := callNodes(t, c.core, task.ID, "node_write", map[string]any{"id": people, "body": "x", "expect": read["hash"]}); !strings.Contains(err, "changed since") {
		t.Fatalf("a stale write: %q", err)
	}
	c.nodes.Archive(people, byUser)
	if err := appendAs(t, c.core, task.ID, people); !strings.Contains(err, "archived") {
		t.Fatalf("an archived node: %q", err)
	}
	// It never closes a node: it has no tool for it.
	for _, name := range nodesTools {
		if name == "node_set" || name == "node_archive" {
			t.Fatalf("a task has %s", name)
		}
	}
}
