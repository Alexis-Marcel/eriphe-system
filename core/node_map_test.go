package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// shopGraph is a made-up domain: a shop, its branches and their notes,
// with more outages than a map lists.
func shopGraph(t *testing.T, c *core) map[string]string {
	t.Helper()
	ids := map[string]string{}
	add := func(title, description, parent string) {
		ids[title] = mustNode(t, c, nodestore.New{Title: title, Description: description, Parent: ids[parent]})
	}
	add("Boutique", "Le domaine de la boutique.", "")
	add("Infra", "Où tourne la boutique.", "Boutique")
	add("Livraison", "De la branche à la prod.", "Infra")
	add("Observabilité", "Logs et alertes.", "Infra")
	add("Prod", "La surveillance.", "Boutique")
	for i := range mapLeaves + 3 {
		add(fmt.Sprintf("Panne %d", i), "Une coupure brève.", "Prod")
	}
	add("Ma cuisine", "Les recettes.", "")
	return ids
}

// The map lists the nodes as a tree, by level, the widest branches first,
// and folds a long list of leaves to its count.
func TestGraphMap(t *testing.T) {
	c := graphCore(t)
	ids := shopGraph(t, c)
	m, shown := c.graphMap(mapOf{most: mapMax, whole: true})
	for _, want := range []string{
		"- " + ids["Boutique"] + " « Boutique » (19) — Le domaine de la boutique.",
		"  - " + ids["Prod"] + " « Prod » (15) — La surveillance.",
		"  - " + ids["Infra"] + " « Infra » (2) — ",
		"    - " + ids["Livraison"] + " « Livraison » — De la branche à la prod.",
		"- " + ids["Ma cuisine"] + " « Ma cuisine » — ",
	} {
		if !strings.Contains(m, want) {
			t.Errorf("the map lacks %q:\n%s", want, m)
		}
	}
	if strings.Contains(m, "Panne") || len(shown) != 6 {
		t.Errorf("%d shown:\n%s", len(shown), m)
	}
	if strings.Index(m, "Boutique") > strings.Index(m, "Ma cuisine") {
		t.Errorf("the widest branch is not first:\n%s", m)
	}
	// Two levels; an archived node is not there.
	if err := c.nodes.Archive(ids["Ma cuisine"], "user"); err != nil {
		t.Fatal(err)
	}
	if m, _ := c.graphMap(mapOf{most: mapMax, depth: 2, whole: true}); strings.Contains(m, "Livraison") || strings.Contains(m, "cuisine") || !strings.Contains(m, "« Infra » (2)") {
		t.Errorf("two levels:\n%s", m)
	}
}

// A map stays within its room: a list that does not fit is a count, and
// the first one is cut where the room ends.
func TestGraphMapCapped(t *testing.T) {
	c := graphCore(t)
	for i := range 60 {
		top := mustNode(t, c, nodestore.New{Title: fmt.Sprintf("Sujet %d", i), Description: strings.Repeat("long à décrire ", 20)})
		mustNode(t, c, nodestore.New{Title: "Partie", Parent: top})
	}
	m, shown := c.graphMap(mapOf{most: 1500, whole: true})
	if n := runeLen(m); n > 1500 || n < 1000 {
		t.Errorf("%d runes", n)
	}
	if want := fmt.Sprintf("- … +%d", 60-len(shown)); !strings.HasSuffix(m, want) {
		t.Errorf("the rest is not counted (%s):\n%s", want, m)
	}
}

// With long, a long list is folded only when it does not fit.
func TestGraphMapLongLists(t *testing.T) {
	c := graphCore(t)
	shopGraph(t, c)
	m, _ := c.graphMap(mapOf{most: mapMax, long: true})
	if n := strings.Count(m, "« Panne"); n != mapLeaves+3 {
		t.Errorf("%d outages with room for all:\n%s", n, m)
	}
	m, _ = c.graphMap(mapOf{most: 600, long: true})
	if strings.Contains(m, "« Panne") || !strings.Contains(m, "« Prod » (15)") {
		t.Errorf("no room for the outages:\n%s", m)
	}
}

// node_find with a branch and nothing to look for in it gives its map,
// its leaves listed.
func TestNodeFindUnderGivesTheMap(t *testing.T) {
	c := graphCore(t)
	ids := shopGraph(t, c)
	m, _ := mustBrainNodes(t, c, "node_find", map[string]any{"under": ids["Prod"]})["map"].(string)
	if n := strings.Count(m, "« Panne"); n != mapLeaves+3 {
		t.Errorf("%d outages:\n%s", n, m)
	}
	if _, msg := brainNodes(t, c, "node_find", map[string]any{"under": "nowhere1"}); !strings.Contains(msg, "no node") {
		t.Errorf("a node not there: %q", msg)
	}
}

// A fresh session of the brain sees what exists, at rest too.
func TestContextPackHoldsTheMap(t *testing.T) {
	c := graphCore(t)
	ids := shopGraph(t, c)
	pack, _ := c.contextPack()
	if !strings.Contains(pack, "La carte de son graphe") || !strings.Contains(pack, ids["Infra"]+" « Infra » (2)") || strings.Contains(pack, "« Livraison »") {
		t.Errorf("the pack:\n%s", pack)
	}
}

// A task on an outage sees the domain's other notes; one whose domain is
// all around it already is given no map.
func TestTaskGetsItsDomainsMap(t *testing.T) {
	c := graphCore(t)
	ids := shopGraph(t, c)
	b := c.surroundings(ids["Panne 3"], false)
	if !strings.Contains(b, "The map of its domain, under "+ids["Boutique"]) || !strings.Contains(b, "« Observabilité » — Logs et alertes.") || strings.Contains(b, "cuisine") {
		t.Errorf("a leaf's surroundings:\n%s", b)
	}
	t.Logf("%d runes:\n%s", runeLen(b), b)
	for _, title := range []string{"Ma cuisine", "Prod"} {
		b := c.surroundings(ids[title], false)
		if got := strings.Contains(b, "The map of its domain"); got != (title == "Prod") {
			t.Errorf("%s, map %v:\n%s", title, got, b)
		}
	}
}
