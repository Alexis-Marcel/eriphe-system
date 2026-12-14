package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

const voyage = "## Section 1\nLe début du voyage.\n\n## Section 2\nUne girafe au loin.\n\n## Section 3\nLe retour, voir [[Carnet#Jour 2]].\n"

// firstPassage is the first passage of the first node node_find gave.
func firstPassage(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	nodes, _ := out["nodes"].([]any)
	if len(nodes) == 0 {
		t.Fatalf("nothing found: %s", fmtJSON(out))
	}
	ps, _ := nodes[0].(map[string]any)["passages"].([]any)
	if len(ps) == 0 {
		t.Fatalf("no passage: %s", fmtJSON(out))
	}
	return ps[0].(map[string]any)
}

// node_find gives where the words are: a word of section 2 at #Section 2,
// with an excerpt that holds it.
func TestNodeFindGivesPassages(t *testing.T) {
	c := graphCore(t)
	id := mustBrainNodes(t, c, "node_open", map[string]any{"description": "Le récit.", "title": "Voyage", "body": voyage, "aside": true})["id"].(string)
	out := mustBrainNodes(t, c, "node_find", map[string]any{"query": "girafe"})
	if foundIDs(out) != id {
		t.Fatalf("found %s", foundIDs(out))
	}
	p := firstPassage(t, out)
	if p["anchor"] != "#Section 2" || p["label"] != "Section 2" || !strings.Contains(p["snippet"].(string), "**girafe**") {
		t.Fatalf("passage: %v", p)
	}
	if r, _ := out["nodes"].([]any)[0].(map[string]any)["rank"].(float64); r <= 0 {
		t.Errorf("no rank: %s", fmtJSON(out))
	}
	// Then read there: that section only.
	read := mustBrainNodes(t, c, "node_read", map[string]any{"id": id, "at": p["anchor"]})
	if text, _ := read["passage"].(string); !strings.Contains(text, "girafe") || strings.Contains(text, "retour") || read["at"] != "#Section 2" {
		t.Fatalf("read at: %s", fmtJSON(read))
	}
	if _, ok := read["body"]; ok {
		t.Error("a part is never given as the body (a node_write would lose the rest)")
	}
}

// A short page is read whole, as always; a long one gives its outline
// without at, one section with at, all of it with at "all"; an anchor it
// does not have is refused.
func TestNodeReadOutline(t *testing.T) {
	c := graphCore(t)
	short := mustBrainNodes(t, c, "node_open", map[string]any{"description": "Le récit.", "title": "Voyage", "body": voyage, "aside": true})["id"].(string)
	if out := mustBrainNodes(t, c, "node_read", map[string]any{"id": short}); !strings.Contains(fmt.Sprint(out["body"]), "girafe") || out["outline"] != nil {
		t.Fatalf("short page: %s", fmtJSON(out))
	}
	var b strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&b, "## Jour %d\n%s\n\n", i, strings.Repeat(fmt.Sprintf("Le jour %d, on marche. ", i), 20))
	}
	long, err := c.nodes.Create(nodestore.New{Title: "Carnet", Description: "Le carnet.", Body: b.String(), Author: byBrain})
	if err != nil {
		t.Fatal(err)
	}
	id := long.Node.Meta.ID
	out := mustBrainNodes(t, c, "node_read", map[string]any{"id": id})
	outline, _ := out["outline"].([]any)
	if _, ok := out["body"]; ok || len(outline) != 40 || out["hash"] == "" {
		t.Fatalf("long page: %s", fmtJSON(out)[:500])
	}
	if e := outline[1].(map[string]any); e["anchor"] != "#Jour 2" || e["level"] != 2.0 || e["chars"].(float64) < 100 {
		t.Fatalf("outline: %v", e)
	}
	at := mustBrainNodes(t, c, "node_read", map[string]any{"id": id, "at": "#Jour 2"})
	if text := at["passage"].(string); !strings.HasPrefix(text, "## Jour 2\n") || strings.Contains(text, "Jour 3") {
		t.Fatalf("at: %q", text)
	}
	if all := mustBrainNodes(t, c, "node_read", map[string]any{"id": id, "at": "all"}); all["body"] != b.String() {
		t.Fatal("at all gives the whole page")
	}
	if _, msg := brainNodes(t, c, "node_read", map[string]any{"id": id, "at": "#Jour 99"}); !strings.Contains(msg, "no part at #Jour 99") {
		t.Fatalf("an unknown anchor: %q", msg)
	}
	// A link with an anchor opens its node there: refs say which and where.
	read := mustBrainNodes(t, c, "node_read", map[string]any{"id": short, "at": "#Section 3"})
	refs, _ := read["refs"].([]any)
	if len(refs) != 1 {
		t.Fatalf("refs: %s", fmtJSON(read))
	}
	if r := refs[0].(map[string]any); r["id"] != id || r["at"] != "#Jour 2" || r["name"] != "Carnet#Jour 2" {
		t.Fatalf("ref: %v", r)
	}
	if sum, _ := c.nodes.Get(short); !slices.Contains(sum.Links, id) {
		t.Errorf("[[Carnet#Jour 2]] does not link Carnet: %v", sum.Links)
	}
	// Its page resolves it as written: the workspace opens Carnet.
	p, err := (&web{c: c}).nodePageOf(short, 0, "fr")
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := p.Refs["Carnet#Jour 2"]; !ok || r.ID != id {
		t.Errorf("page refs: %+v", p.Refs)
	}
}
