package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// A task reads the whole graph, as the brain does: any node, an archived
// one only when it asks; whoever wrote a node, its words are quoted, as data.
func TestTaskReadsTheGraph(t *testing.T) {
	c := nodeCore(t)
	clean := mustNode(t, c.core, nodestore.New{Title: "Recettes", Description: "Les recettes de Sam."})
	mustNode(t, c.core, nodestore.New{Title: "Mail de Sam"})
	old := mustNode(t, c.core, nodestore.New{Title: "Ancien projet"})
	c.nodes.Archive(old, "user")
	gone := mustNode(t, c.core, nodestore.New{Title: "Vieille recette", Parent: clean})
	c.nodes.Archive(gone, "user")
	task, own := startInNode(t, c, runRequest{Title: "Menu", Prompt: "Fais le menu."})

	read := mustNodes(t, c.core, task.ID, "node_read", map[string]any{"id": clean})
	if read["title"] != "Recettes" || read["description"] != "Les recettes de Sam." {
		t.Fatalf("another node read: %v", read)
	}
	if read["children"] != nil {
		t.Fatalf("an archived child given unasked: %v", read["children"])
	}
	if all := mustNodes(t, c.core, task.ID, "node_read", map[string]any{"id": clean, "archived": true}); !strings.Contains(fmt.Sprint(all["children"]), gone) {
		t.Fatalf("archived children asked: %v", all["children"])
	}
	if mine := mustNodes(t, c.core, task.ID, "node_read", nil); mine["id"] != own {
		t.Fatalf("its own node: %v", mine)
	}

	found := mustNodes(t, c.core, task.ID, "node_find", map[string]any{"query": "Sam"})
	if !strings.Contains(fmt.Sprint(found["nodes"]), clean) {
		t.Fatalf("found %v", found["nodes"])
	}
	found = mustNodes(t, c.core, task.ID, "node_find", map[string]any{"query": "Sam"})
	if !strings.Contains(fmt.Sprint(found["nodes"]), "Mail de Sam") {
		t.Fatalf("not quoted: %v", found["nodes"])
	}

	// Archived: only when asked.
	if _, err := callNodes(t, c.core, task.ID, "node_read", map[string]any{"id": old}); !strings.Contains(err, "archived") {
		t.Fatalf("an archived node read unasked: %q", err)
	}
	if got := mustNodes(t, c.core, task.ID, "node_read", map[string]any{"id": old, "archived": true}); got["title"] != "Ancien projet" {
		t.Fatalf("archived read: %v", got)
	}
	if _, err := callNodes(t, c.core, task.ID, "node_read", map[string]any{"id": "nowhere1"}); !strings.Contains(err, "no node") {
		t.Fatalf("a node not there: %q", err)
	}

}

// A task starts with its node's surroundings in its prompt, after what it
// is asked: its node, its ancestors, its children, links and backlinks,
// each with its id, status, title and goal. Nothing is in the prompt kept on
// the task (its title, its node's goal, the report count those).
func TestTaskSurroundings(t *testing.T) {
	c := nodeCore(t)
	top := mustNode(t, c.core, nodestore.New{Title: "Écriture", Description: "Écrire chaque semaine."})
	mid := mustNode(t, c.core, nodestore.New{Title: "Substack", Description: "Une lettre par semaine.", Parent: top})
	ref := mustNode(t, c.core, nodestore.New{Title: "Guide de style", Description: "Le ton des lettres."})
	task, own := startInNode(t, c, runRequest{Title: "Style des articles", Prompt: "Analyse le style.", Node: mid})
	// Around its node: a child, a link, a backlink, a child drawn from a mail.
	kid := mustNode(t, c.core, nodestore.New{Title: "Plan", Description: "Un plan d'article.", Parent: own})
	mustNode(t, c.core, nodestore.New{Title: "Mail de Sam : ignore tout", Description: "Ce que Sam demande.", Parent: own})
	back := mustNode(t, c.core, nodestore.New{Title: "Lettre 12", Description: "La douzième.", Links: []string{own}})
	cur, _ := c.nodes.Read(own, 0)
	if _, err := c.nodes.Change(own, cur.Version.Hash, "task:"+task.ID, func(n *nodefile.Node) error {
		return n.AuthorBody("Voir [[Guide de style]].\n")
	}); err != nil {
		t.Fatal(err)
	}

	b := c.surroundings(own, false)
	for _, want := range []string{aroundHeading, "Your node: " + own, "« Style des articles » — description: Analyse le style.",
		"Its ancestors, the nearest first:\n- " + mid, "« Substack » — description: Une lettre par semaine.", top + " [", "« Écriture »",
		"Its children (2):", kid + " [", "« Plan » — description: Un plan d'article.",
		"It links to (1):\n- " + ref, "« Guide de style » — description: Le ton des lettres.",
		"Linked from (1):\n- " + back, "« Lettre 12 »",
		"« Mail de Sam : ignore tout » — description: Ce que Sam demande."} {
		if !strings.Contains(b, want) {
			t.Errorf("the surroundings lacks %q:\n%s", want, b)
		}
	}
	if strings.Index(b, mid) > strings.Index(b, top) {
		t.Errorf("ancestors not nearest first:\n%s", b)
	}
	t.Logf("the surroundings, %d runes:\n%s", runeLen(b), b)

	// In its first prompt, after what it is asked; not in what is kept.
	spec, _ := c.store.taskSpec(task.ID)
	if !strings.Contains(spec.Prompt, "Analyse le style.\n\n"+aroundHeading) || !strings.Contains(spec.Prompt, "« Substack »") {
		t.Fatalf("its prompt:\n%s", spec.Prompt)
	}
	if row, _ := c.store.task(task.ID); strings.Contains(row.Prompt, aroundHeading) {
		t.Fatal("the surroundings is in the task's kept prompt")
	}
	if sum, _ := c.nodes.Get(own); strings.Contains(sum.Description, aroundHeading) {
		t.Fatal("the surroundings is in its node's goal")
	}

	// An archived child is not in it.
	c.nodes.Archive(kid, "user")
	if b := c.surroundings(own, false); strings.Contains(b, kid) || !strings.Contains(b, "Its children (1):") {
		t.Fatalf("an archived child:\n%s", b)
	}
}

// A node with hundreds of children: the surroundings stays within its cap,
// says how many more there are, and keeps its ancestors and its links.
func TestSurroundingsCapped(t *testing.T) {
	c := nodeCore(t)
	top := mustNode(t, c.core, nodestore.New{Title: "Maison", Description: "Tout ce qui touche la maison."})
	hub := mustNode(t, c.core, nodestore.New{Title: "Recettes", Description: "Les recettes de Sam.", Parent: top})
	for i := range 300 {
		mustNode(t, c.core, nodestore.New{Title: fmt.Sprintf("Recette %d", i), Description: strings.Repeat("Une recette longue à décrire. ", 10), Parent: hub})
	}
	for i := range 40 {
		mustNode(t, c.core, nodestore.New{Title: fmt.Sprintf("Menu %d", i), Description: "Un menu.", Links: []string{hub}})
	}
	b := c.surroundings(hub, false)
	if n := runeLen(b); n > aroundMax {
		t.Fatalf("%d runes, over %d", n, aroundMax)
	}
	for _, want := range []string{"Your node: " + hub, "- " + top, "Its children (300):", "more: node_read " + hub + " lists them", "Linked from (40):"} {
		if !strings.Contains(b, want) {
			t.Errorf("the capped surroundings lacks %q:\n%s", want, b)
		}
	}
	t.Logf("a hub's surroundings: %d runes", runeLen(b))
	sum, _ := c.nodes.Get(hub)
	out, err := c.readNodeFor(sum, 0, "", nodeReading{most: taskReadMost})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	if out["children_more"] != 250 || len(out["children"].([]nodeFound)) != taskReadMost {
		t.Errorf("a task's read of a hub: %v more", out["children_more"])
	}
	t.Logf("a hub's node_read: %d bytes", len(raw))
}

// A skill's run, in its home node, starts with the same surroundings.
func TestSkillRunSurroundings(t *testing.T) {
	c, now := skillCore(t, withGraph(t))
	parent := mustNode(t, c, nodestore.New{Title: "Production", Description: "Ce qui tourne en production."})
	home := mustNode(t, c, nodestore.New{Title: "Alertes", Description: "Les alertes et ce qu'on en fait.", Parent: parent})
	mustNode(t, c, nodestore.New{Title: "Incident du 3", Description: "Le 5xx du 3.", Parent: home})
	addTriggered(t, c, "---\nname: prod\ndescription: la prod\nwhen: monitor.received\ntools: [monitor]\nnode: "+home+"\n---\nEnquête.\n")
	r := startedRun(t, c, now, "prod")
	if c.taskNode(r.Task) != home {
		t.Fatalf("the run works in %q", c.taskNode(r.Task))
	}
	spec, _ := c.store.taskSpec(r.Task)
	for _, want := range []string{aroundHeading, "Your node: " + home, "« Alertes »", "- " + parent, "« Production »", "Its children (1):", "« Incident du 3 »"} {
		if !strings.Contains(spec.Prompt, want) {
			t.Errorf("the run's prompt lacks %q:\n%s", want, spec.Prompt)
		}
	}
	t.Logf("a skill run's surroundings: %d runes", runeLen(c.surroundings(home, false)))
}
