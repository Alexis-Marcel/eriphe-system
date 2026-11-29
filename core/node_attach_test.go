package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
)

// The photo of a shirt the user sends is kept with the shirt's node
// (#748): node_set with the attachment's id as a property's value makes a
// file node that carries it (its bytes in the nodes' files), the property
// links it, the page shows it, served by eriphe-core.
func TestAttachmentToFileNode(t *testing.T) {
	tw, _ := graphWeb(t)
	c := tw.c
	photo := pngBytes(t)
	a := attach(t, c, "chemise.png", photo)
	id := mustBrainNodes(t, c, "node_open", map[string]any{"description": "Un but.", "title": "Chemise bleue", "aside": true})["id"].(string)
	out := mustBrainNodes(t, c, "node_set", map[string]any{"id": id, "props": map[string]any{"tags": []any{"vêtement"}, "couleur": "bleu", "photo": a.ID}})
	link, _ := out["files"].(map[string]any)["photo"].(string)
	if link != "[[chemise]]" {
		t.Fatalf("node_set: %s", fmtJSON(out))
	}
	if len(c.turnTaint()) != 0 {
		t.Fatal("the user's own photo tainted the turn")
	}

	// The file node carries it; the property links it.
	found, err := c.nodes.Resolve(id, []string{"chemise"})
	if err != nil || found["chemise"].ID == "" {
		t.Fatalf("no file node: %v %v", found, err)
	}
	fid := found["chemise"].ID
	f, m, err := c.nodes.NodeFile(fid)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(f)
	f.Close()
	if string(got) != string(photo) || m.FileType != "image/png" || m.FileSize != int64(len(photo)) || m.Description != "photo de Chemise bleue" {
		t.Fatalf("file node %+v", m)
	}
	if fd, _ := c.nodes.Read(fid, 0); fd.Node.Meta.OpenedBy == nil || fd.Node.Meta.OpenedBy.Node != id {
		t.Fatalf("its origin: %+v", fd.Node.Meta.OpenedBy)
	}
	d, _ := c.nodes.Read(id, 0)
	if got := fmtJSON(d.Node.Meta.Props()); !strings.Contains(got, "[[chemise]]") {
		t.Fatalf("property: %s", got)
	}

	// The page shows it, as eriphe-core serves it.
	p, err := tw.w.nodePageOf(id, 0, "fr")
	if err != nil {
		t.Fatal(err)
	}
	var shown *pageProp
	for i := range p.Props {
		if p.Props[i].Key == "photo" {
			shown = &p.Props[i]
		}
	}
	if shown == nil || len(shown.Media) != 1 || !shown.Media[0].Image || !strings.HasPrefix(shown.Media[0].Src, mediaPath+"?") {
		t.Fatalf("page props: %s", fmtJSON(p.Props))
	}
	code, body, h := tw.do("GET", shown.Media[0].Src, nil, nil)
	if code != http.StatusOK || body != string(photo) || h.Get("Content-Type") != "image/png" || h.Get("Content-Disposition") != "inline" {
		t.Fatalf("served %d %v", code, h)
	}
	// The file node's own page carries it.
	if fp, err := tw.w.nodePageOf(fid, 0, "fr"); err != nil || fp.File == nil || fp.File.Src != shown.Media[0].Src {
		t.Fatalf("the file node's page: %v %+v", err, fp.File)
	}

	// An address eriphe-core did not sign is refused.
	if code, _, _ := tw.do("GET", mediaPath+"?u=file%3A"+fid+"%2F"+m.File+"&s=forged", nil, nil); code != http.StatusForbidden {
		t.Fatalf("a forged address served: %d", code)
	}

	// The brain's node_find still gives the property as it is written.
	nodes := mustBrainNodes(t, c, "node_find", map[string]any{"tags": []any{"vêtement"}, "columns": []any{"photo"}})
	if raw, _ := json.Marshal(nodes["nodes"]); !strings.Contains(string(raw), `"photo":"[[chemise]]"`) {
		t.Fatalf("node_find: %s", raw)
	}

	// The same name again: another title, so that each link opens its own.
	b := attach(t, c, "chemise.png", photo)
	out = mustBrainNodes(t, c, "node_set", map[string]any{"id": id, "props": map[string]any{"dos": b.ID}})
	if link, _ := out["files"].(map[string]any)["dos"].(string); link != "[[chemise 2]]" {
		t.Fatalf("again: %s", fmtJSON(out))
	}
}

// A recipe's PDF is kept too, and served as a download; what a node
// cannot keep is refused with why, and nothing is kept.
func TestAttachmentToFileNodeLimits(t *testing.T) {
	tw, _ := graphWeb(t)
	c := tw.c
	id := mustBrainNodes(t, c, "node_open", map[string]any{"description": "Un but.", "title": "Tarte aux pommes", "aside": true})["id"].(string)
	pdf := attach(t, c, "recette.pdf", []byte("%PDF-1.4\n1 0 obj<<>>endobj\ntrailer<<>>\n%%EOF"))
	out := mustBrainNodes(t, c, "node_set", map[string]any{"id": id, "props": map[string]any{"recette": []any{pdf.ID}}})
	kept, _ := out["files"].(map[string]any)["recette"].([]any)
	if len(kept) != 1 || kept[0] != "[[recette]]" {
		t.Fatalf("pdf: %s", fmtJSON(out))
	}
	p, _ := tw.w.nodePageOf(id, 0, "fr")
	if len(p.Props) != 1 || len(p.Props[0].Media) != 1 || p.Props[0].Media[0].Image {
		t.Fatalf("page: %s", fmtJSON(p.Props))
	}
	// The page draws it itself (PdfView.tsx): the file is still served
	// as a download, in a sandbox, never run in the workspace's origin.
	code, _, h := tw.do("GET", p.Props[0].Media[0].Src, nil, nil)
	for k, want := range map[string]string{"Content-Type": "application/pdf", "Content-Disposition": "attachment",
		"Content-Security-Policy": "default-src 'none'; sandbox", "X-Content-Type-Options": "nosniff"} {
		if code != http.StatusOK || h.Get(k) != want {
			t.Fatalf("pdf served %d, %s %q, want %q", code, k, h.Get(k), want)
		}
	}

	before, _ := c.nodes.Graph()
	text := attach(t, c, "notes.txt", []byte("2 œufs"))
	photo := attach(t, c, "tarte.png", pngBytes(t))
	for _, x := range []struct {
		props map[string]any
		want  string
	}{
		{map[string]any{"photo": text.ID}, "an image or a PDF only"},
		{map[string]any{"photo": "att_00000000000000000000000000000000"}, "no such attachment"},
		{map[string]any{"photo": photo.ID, "bad:key": "x"}, "property's name"}, // refused before the file is kept
	} {
		if _, msg := brainNodes(t, c, "node_set", map[string]any{"id": id, "props": x.props}); !strings.Contains(msg, x.want) {
			t.Errorf("%v: %q, want %q", x.props, msg, x.want)
		}
	}
	if after, _ := c.nodes.Graph(); len(after) != len(before) {
		t.Fatalf("file nodes made by refused writes: %d, then %d", len(before), len(after))
	}
	// From a channel the user did not trust: the turn is tainted, the
	// node and its file node external, the file node's title not trusted.
	other := mustBrainNodes(t, c, "node_open", map[string]any{"description": "Un but.", "title": "Autre", "aside": true})["id"].(string)
	stored, _ := c.store.attachment(photo.ID)
	c.store.setMsgTaint(stored.Seq, channelTaint("Salon"))
	mustBrainNodes(t, c, "node_set", map[string]any{"id": other, "props": map[string]any{"photo": photo.ID}})
	if sum, _ := c.nodes.Get(other); !sum.External {
		t.Fatal("a photo from an untrusted channel left the node trusted")
	}
	found, _ := c.nodes.Resolve(other, []string{"tarte"})
	if x := found["tarte"]; !x.External || !x.TitleExternal() || !nodefile.ValidFileName(mustMeta(t, c, x.ID).File) {
		t.Fatalf("its file node: %+v", x)
	}
}

func mustMeta(t *testing.T, c *core, id string) nodefile.Meta {
	t.Helper()
	d, err := c.nodes.Read(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	return d.Node.Meta
}
