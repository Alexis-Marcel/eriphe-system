package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// openStudy opens a node as the brain and sets its properties.
func openStudy(t *testing.T, c *core, title string, props map[string]any) string {
	t.Helper()
	id := mustBrainNodes(t, c, "node_open", map[string]any{"description": "Un but.", "title": title, "aside": true})["id"].(string)
	mustBrainNodes(t, c, "node_set", map[string]any{"id": id, "props": props})
	return id
}

// foundIDs are the ids node_find gave, in order.
func foundIDs(out map[string]any) string {
	var ids []string
	for _, n := range out["nodes"].([]any) {
		ids = append(ids, n.(map[string]any)["id"].(string))
	}
	return strings.Join(ids, " ")
}

// node_set sets and removes a node's properties and tags; node_find
// filters on them, sorts by one, and gives the columns asked for beside
// each node's fields.
func TestNodeFindByProps(t *testing.T) {
	c := graphCore(t)
	a := openStudy(t, c, "Étude sur le sommeil", map[string]any{"tags": []any{"etude/sante"}, "statut": "en attente", "pages": 12})
	b := openStudy(t, c, "Étude sur le café", map[string]any{"tags": []any{"etude"}, "statut": "en attente", "pages": 30, "rendu": "2026-12-01"})
	openStudy(t, c, "Tarte", map[string]any{"tags": []any{"cuisine/recette"}, "temps": 15})
	out := mustBrainNodes(t, c, "node_find", map[string]any{"tags": []any{"etude"}, "where": []any{map[string]any{"key": "statut", "value": "en attente"}},
		"sort": "pages", "desc": true, "columns": []any{"pages", "rendu", "tags", "title"}})
	if got := foundIDs(out); got != b+" "+a {
		t.Fatalf("found %s, want %s %s", got, b, a)
	}
	first := out["nodes"].([]any)[0].(map[string]any)
	if first["pages"] != 30.0 || first["rendu"] != "2026-12-01" || first["title"] != "Étude sur le café" || !slices.Equal(anyStrings(first["tags"]), []string{"etude"}) {
		t.Fatalf("columns: %v", first)
	}
	// A column comes under the name asked.
	if raw := fmtJSON(mustBrainNodes(t, c, "node_find", map[string]any{"query": "café", "columns": []any{"Pages"}})); !strings.Contains(raw, `"Pages":30`) {
		t.Fatalf("a column's name: %s", raw)
	}
	// Its page shows its tags and properties.
	p, err := (&web{c: c}).nodePageOf(b, 0, "fr")
	if err != nil {
		t.Fatal(err)
	}
	if raw := fmtJSON(p); !strings.Contains(raw, `"tags":["etude"]`) || !strings.Contains(raw, `{"key":"pages","value":30,"kind":"number"}`) ||
		!strings.Contains(raw, `{"key":"rendu","value":"2026-12-01","kind":"date"}`) {
		t.Fatalf("page: %s", raw)
	}
	if got := foundIDs(mustBrainNodes(t, c, "node_find", map[string]any{"query": "sommeil", "tags": []any{"etude"}})); got != a {
		t.Fatalf("words and tags: %s", got)
	}
	if got := foundIDs(mustBrainNodes(t, c, "node_find", map[string]any{"where": []any{map[string]any{"key": "rendu", "op": "<", "value": "2027-01-01"}}})); got != b {
		t.Fatalf("a date: %s", got)
	}
	mustBrainNodes(t, c, "node_set", map[string]any{"id": b, "props": map[string]any{"statut": nil, "tags": []any{"etude/fini"}}})
	if got := foundIDs(mustBrainNodes(t, c, "node_find", map[string]any{"where": []any{map[string]any{"key": "statut", "op": "exists"}}, "tags": []any{"etude"}})); got != a {
		t.Fatalf("after removing statut: %s", got)
	}
	if _, msg := brainNodes(t, c, "node_set", map[string]any{"id": a, "props": map[string]any{"title": "x"}}); msg == "" {
		t.Error("node_set wrote a known field as a property")
	}
	if _, msg := brainNodes(t, c, "node_find", map[string]any{"where": []any{map[string]any{"key": "pages", "op": "~", "value": 1}}}); msg == "" {
		t.Error("an unknown op is not refused")
	}
	// Without words nor filters, as before: those at work or waiting,
	// then the last changed.
	if got := foundIDs(mustBrainNodes(t, c, "node_find", map[string]any{})); len(strings.Fields(got)) != 3 {
		t.Fatalf("no filter: %s", got)
	}
}

func anyStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

// Found by words: each node with its path, ten by default, one passage
// each when they are many, and a word said when others hold too.
func TestNodeFindShortAnswer(t *testing.T) {
	c := graphCore(t)
	house := mustNode(t, c, nodestore.New{Title: "Maison"})
	works := mustNode(t, c, nodestore.New{Title: "Travaux", Parent: house})
	body := "## Murs\nDe la peinture.\n\n## Plafond\nEncore de la peinture.\n"
	for i := range 12 {
		mustNode(t, c, nodestore.New{Title: fmt.Sprintf("Pièce %d", i), Parent: works, Body: body})
	}
	out := mustBrainNodes(t, c, "node_find", map[string]any{"query": "peinture"})
	nodes := out["nodes"].([]any)
	if len(nodes) != nodeFindWords || out["more"] == nil {
		t.Fatalf("%d nodes, more %v", len(nodes), out["more"])
	}
	first := nodes[0].(map[string]any)
	if first["path"] != "Maison › Travaux" || len(first["passages"].([]any)) != 1 {
		t.Fatalf("a node found: %v", first)
	}
	few := mustBrainNodes(t, c, "node_find", map[string]any{"query": "peinture", "limit": 2})["nodes"].([]any)
	if len(few) != 2 || len(few[0].(map[string]any)["passages"].([]any)) != 2 {
		t.Fatalf("few nodes give their passages: %v", few)
	}
	if out := mustBrainNodes(t, c, "node_find", map[string]any{"query": "pièce", "under": works, "limit": 50}); len(out["nodes"].([]any)) != 12 || out["more"] != nil {
		t.Fatalf("under: %v", out)
	}
	if _, msg := brainNodes(t, c, "node_find", map[string]any{"query": "x", "under": "nowhere1"}); !strings.Contains(msg, "no node") {
		t.Errorf("under a node not there: %q", msg)
	}
}
