package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// tenPagePDF is a PDF of pages, each showing its text, with a correct
// xref table (as passage's own test builds one).
func tenPagePDF(texts []string) []byte {
	objs := []string{"<< /Type /Catalog /Pages 2 0 R >>", "", "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"}
	var kids []string
	for i, t := range texts {
		pageObj, contentObj := 4+2*i, 5+2*i
		kids = append(kids, fmt.Sprintf("%d 0 R", pageObj))
		stream := fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET", t)
		objs = append(objs,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents %d 0 R /Resources << /Font << /F1 3 0 R >> >> >>", contentObj),
			fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
	}
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(texts))
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return b.Bytes()
}

// A file node that carries a PDF is found by a word of its seventh page,
// at #page=7, and node_read there gives that page only; without at, its
// short page and its file's outline.
func TestFileNodePDFPassages(t *testing.T) {
	c := graphCore(t)
	var texts []string
	for i := 1; i <= 10; i++ {
		texts = append(texts, fmt.Sprintf("Contenu de la page %d", i))
	}
	texts[6] = "La clause ornithorynque est page 7"
	d, err := c.nodes.CreateFile(nodestore.New{Title: "Contrat", Description: "Le contrat de location.", Author: byBrain}, bytes.NewReader(tenPagePDF(texts)), "pdf")
	if err != nil {
		t.Fatal(err)
	}
	id := d.Node.Meta.ID
	out := mustBrainNodes(t, c, "node_find", map[string]any{"query": "ornithorynque"})
	if foundIDs(out) != id {
		t.Fatalf("found %s", foundIDs(out))
	}
	if p := firstPassage(t, out); p["anchor"] != "#page=7" {
		t.Fatalf("passage %v", p)
	}
	read := mustBrainNodes(t, c, "node_read", map[string]any{"id": id, "at": "#page=7"})
	if text, _ := read["passage"].(string); !strings.Contains(text, "ornithorynque") || strings.Contains(text, "page 6") || strings.Contains(text, "page 8") || read["at"] != "#page=7" {
		t.Fatalf("read at: %s", fmtJSON(read))
	}
	whole := mustBrainNodes(t, c, "node_read", map[string]any{"id": id})
	if outline, _ := whole["outline"].([]any); len(outline) < 10 {
		t.Fatalf("no outline of its file: %s", fmtJSON(whole))
	}
}
