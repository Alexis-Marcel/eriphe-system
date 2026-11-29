package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// A node that carries a file is on the graph with what its file is (the
// workspace draws it small and pale, hidden unless shown), and stays out
// of the brain's lists: the nodes at work or waiting, and node_find with
// neither words nor filters; node_find by words, tags or properties
// still finds it.
func TestFileNodesLeftOutOfBrainLists(t *testing.T) {
	c := graphCore(t)
	note := mustNode(t, c, nodestore.New{Title: "Factures 2026"})
	d, err := c.nodes.CreateFile(nodestore.New{Title: "Facture ornithorynque", Parent: note, Author: byBrain}, bytes.NewReader(pngBytes(t)), "png")
	if err != nil {
		t.Fatal(err)
	}
	file := d.Node.Meta.ID
	setStatus(t, c, note, nodeWaits)
	setStatus(t, c, file, nodeWaits)

	rows, err := c.graphRows()
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, r := range rows {
		kinds[r.ID] = r.File
	}
	if len(kinds) != 2 || kinds[file] != "image" || kinds[note] != "" {
		t.Fatalf("graph rows' files: %v", kinds)
	}

	var active []string
	for _, x := range c.activeNodes(0) {
		active = append(active, x.ID)
	}
	if strings.Join(active, " ") != note {
		t.Errorf("active nodes %v, want %s alone", active, note)
	}
	if got := foundIDs(mustBrainNodes(t, c, "node_find", map[string]any{})); got != note {
		t.Errorf("node_find without words: %s, want %s alone", got, note)
	}
	if got := foundIDs(mustBrainNodes(t, c, "node_find", map[string]any{"query": "ornithorynque"})); got != file {
		t.Errorf("node_find by words: %s, want %s", got, file)
	}
}
