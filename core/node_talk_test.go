package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// What was said on a node lately, whole and in order: not what waits for
// Eriphe, nor what was said elsewhere or long ago.
func TestNodeTalk(t *testing.T) {
	tw, csrf := graphWeb(t)
	c := tw.c
	id := mustNode(t, c, nodestore.New{Title: "Devis"})
	long := strings.Repeat("Une phrase entière. ", 80)
	now := time.Now().Unix()
	for _, m := range []struct {
		at          int64
		role, text  string
		read        int
		node, filed string
	}{
		{now - 3*86400, roleUser, "il y a longtemps", 1, id, ""},
		{now - 60, roleUser, "Pourquoi ce prix ?", 1, id, ""},
		{now - 50, roleBrain, long, 1, id, ""},
		{now - 40, roleEvent, "un événement", 1, id, ""},
		{now - 30, roleUser, "ailleurs", 1, "", ""},
		{now - 20, roleBrain, "rangé ici", 1, "", id},
		{now - 10, roleUser, "pas encore lu", 0, id, ""},
	} {
		if _, err := c.store.db.Exec(`INSERT INTO messages (time, role, text, delivered, node, filed) VALUES (?, ?, ?, ?, ?, ?)`, m.at, m.role, m.text, m.read, m.node, m.filed); err != nil {
			t.Fatal(err)
		}
	}
	code, out := gesture(t, tw, csrf, "GET", "/api/nodes/"+id+"/talk", nil)
	lines, _ := out["lines"].([]any)
	var got []string
	for _, l := range lines {
		got = append(got, l.(map[string]any)["text"].(string))
	}
	if code != http.StatusOK || len(got) != 3 || got[0] != "Pourquoi ce prix ?" || got[1] != long || got[2] != "rangé ici" {
		t.Fatalf("%d %q", code, got)
	}
	if first := lines[0].(map[string]any); first["mine"] != true {
		t.Fatalf("whose words: %v", first)
	}
	if code, _ := gesture(t, tw, csrf, "GET", "/api/nodes/aaaaaaaaaa/talk", nil); code != http.StatusNotFound {
		t.Fatalf("no such node: %d", code)
	}
}
