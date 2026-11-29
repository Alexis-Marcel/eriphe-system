package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// capturedPNG is the start of a PNG: enough for its type to be sniffed.
var capturedPNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")

// postTaskMedia posts an image for a task, as its device relays it.
func postTaskMedia(t *testing.T, c *core, task, node, secret string, body []byte) (int, string) {
	t.Helper()
	req := httptest.NewRequest("POST", "/v1/device/tasks/"+task+"/media?node="+node, bytes.NewReader(body))
	req.SetPathValue("id", task)
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Eriphe-Device", "pc")
	rec := httptest.NewRecorder()
	c.handleTaskMedia(rec, req)
	return rec.Code, rec.Body.String()
}

// A task's capture becomes a file node under its own node, never
// another's; the page shows it through eriphe-core, signed for that node
// and that file only: it carries nothing out.
func TestTaskMediaInItsNode(t *testing.T) {
	tw, _ := graphWeb(t)
	c := tw.c
	c.store.registerDevice("pc", hashSecret("device-secret"))
	other := mustNode(t, c, nodestore.New{Title: "Autre"})
	mine := mustNode(t, c, nodestore.New{Title: "Prod"})
	c.store.insertTask(&TaskRow{ID: "t-cap", Kind: "worker", Runtime: "claude-code", State: stateRunning, Device: "pc"})
	c.store.insertTask(&TaskRow{ID: "t-none", Kind: "worker", Runtime: "claude-code", State: stateRunning, Device: "pc"})
	if _, err := c.store.db.Exec(`INSERT INTO task_nodes (task, node) VALUES ('t-cap', ?)`, mine); err != nil {
		t.Fatal(err)
	}

	for _, x := range []struct {
		task, node, secret string
		body               []byte
		want               int
	}{
		{"t-cap", mine, "wrong", capturedPNG, http.StatusUnauthorized},
		{"t-nope", mine, "device-secret", capturedPNG, http.StatusNotFound},
		{"t-none", mine, "device-secret", capturedPNG, http.StatusForbidden}, // no node of its own
		{"t-cap", other, "device-secret", capturedPNG, http.StatusForbidden}, // not its node
		{"t-cap", mine, "device-secret", []byte("<svg onload=x>"), http.StatusUnsupportedMediaType},
		{"t-cap", mine, "device-secret", make([]byte, captureMax+1), http.StatusRequestEntityTooLarge},
	} {
		if code, body := postTaskMedia(t, c, x.task, x.node, x.secret, x.body); code != x.want {
			t.Errorf("%s → %s: %d %s, want %d", x.task, x.node, code, body, x.want)
		}
	}
	code, body := postTaskMedia(t, c, "t-cap", mine, "device-secret", capturedPNG)
	if code != http.StatusOK {
		t.Fatalf("kept: %d %s", code, body)
	}
	var got struct{ Node, Title, Type string }
	json.Unmarshal([]byte(body), &got)
	if got.Title != "Capture · Prod" || got.Type != "image/png" {
		t.Fatalf("answered %s", body)
	}
	sum, err := c.nodes.Get(got.Node)
	if err != nil || sum.Parent != mine || !sum.External || sum.TitleExternal() {
		t.Fatalf("its file node %+v %v", sum, err)
	}
	f, m, err := c.nodes.NodeFile(got.Node)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(f)
	f.Close()
	if !bytes.Equal(b, capturedPNG) || !nodefile.ValidFileName(m.File) {
		t.Fatalf("its file %q %+v", b, m)
	}
	// A second capture takes another title.
	if _, body := postTaskMedia(t, c, "t-cap", mine, "device-secret", capturedPNG); !strings.Contains(body, "Capture · Prod 2") {
		t.Errorf("again: %s", body)
	}

	// Embedded in its node's page, the page shows it through eriphe-core.
	d, _ := c.nodes.Read(mine, 0)
	if _, err := c.nodes.Change(mine, d.Version.Hash, byBrain, func(n *nodefile.Node) error { return n.CodeBody("![[" + got.Title + "]]\n") }); err != nil {
		t.Fatal(err)
	}
	p, err := tw.w.nodePageOf(mine, 0, "fr")
	ref := p.Refs[got.Title]
	if err != nil || ref.ID != got.Node || ref.File == nil || !ref.File.Image {
		t.Fatalf("page refs %+v %v", p.Refs, err)
	}
	code, img, h := tw.do("GET", ref.File.Src, nil, nil)
	if code != http.StatusOK || img != string(capturedPNG) || h.Get("Content-Type") != "image/png" || h.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("served %d %q %v", code, img, h)
	}
	// A range is served: a video seeks.
	if code, part, _ := tw.do("GET", ref.File.Src, nil, map[string]string{"Range": "bytes=0-3"}); code != http.StatusPartialContent || part != string(capturedPNG[:4]) {
		t.Errorf("range: %d %q", code, part)
	}
	// A signature is for its address only.
	if code, _, _ := tw.do("GET", "/espace/media?u=file:"+other+"/"+m.File+"&s=x", nil, nil); code != http.StatusForbidden {
		t.Errorf("unsigned: %d", code)
	}
	// Another node, even signed, carries no such file.
	at := fileScheme + other + "/" + m.File
	if code, _, _ := tw.do("GET", mediaPath+"?"+url.Values{"u": {at}, "s": {c.mediaSign(at)}}.Encode(), nil, nil); code != http.StatusNotFound {
		t.Errorf("another node's file served: %d", code)
	}
}
