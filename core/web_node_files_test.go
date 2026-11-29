package main

import (
	"bytes"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// mp4Bytes is the start of an MP4 (an ftyp box), then n bytes that count:
// enough for its type to be sniffed and a range to be read.
func mp4Bytes(n int) []byte {
	b := []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom")
	for i := 0; i < n; i++ {
		b = append(b, byte('a'+i%26))
	}
	return b
}

// A node's file is served from the nodes' files, signed for that node and
// that file: a range asked gets those bytes (a video seeks), the headers
// keep its bytes out of the workspace's origin, and an address eriphe-core
// did not sign, or signed for another node, is refused.
func TestNodeFileServed(t *testing.T) {
	tw, _ := graphWeb(t)
	c := tw.c
	video := mp4Bytes(4000)
	d, err := c.nodes.CreateFile(nodestore.New{Title: "Reel du lundi", Description: "Un Reel de 42 s.", Author: byBrain}, bytes.NewReader(video), "mp4")
	if err != nil {
		t.Fatal(err)
	}
	id := d.Node.Meta.ID
	other := mustNode(t, c, nodestore.New{Title: "Sans fichier"})

	p, err := tw.w.nodePageOf(id, 0, "fr")
	if err != nil || p.File == nil {
		t.Fatalf("page %v %+v", err, p.File)
	}
	f := p.File
	if f.Kind != "video" || f.Image || f.Type != "video/mp4" || f.Ext != "mp4" || f.Size != int64(len(video)) || !strings.HasPrefix(f.Src, filesPath+id+"?s=") || strings.Contains(f.Src, "v=") {
		t.Fatalf("file %+v", f)
	}
	if p.Description != "Un Reel de 42 s." {
		t.Errorf("description %q", p.Description)
	}

	code, body, h := tw.do("GET", f.Src, nil, nil)
	if code != http.StatusOK || body != string(video) {
		t.Fatalf("served %d (%d bytes)", code, len(body))
	}
	for k, want := range map[string]string{
		"Content-Type":            "video/mp4",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox",
		"Content-Disposition":     "inline",
		"Accept-Ranges":           "bytes",
	} {
		if got := h.Get(k); got != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
	// A range: 206 and those bytes only.
	code, part, h := tw.do("GET", f.Src, nil, map[string]string{"Range": "bytes=1000-1099"})
	if code != http.StatusPartialContent || part != string(video[1000:1100]) || h.Get("Content-Range") != "bytes 1000-1099/"+strconv.Itoa(len(video)) {
		t.Errorf("range: %d %q %s", code, part, h.Get("Content-Range"))
	}
	// Its tag: asked again, nothing to send.
	if code, _, _ := tw.do("GET", f.Src, nil, map[string]string{"If-None-Match": h.Get("ETag")}); code != http.StatusNotModified || h.Get("ETag") == "" {
		t.Errorf("again with its tag: %d %q", code, h.Get("ETag"))
	}

	sig := url.Values{"s": {fileSign(id, d.Node.Meta.File)}}.Encode()
	for name, x := range map[string]struct {
		path string
		want int
	}{
		"unsigned":                  {filesPath + id, http.StatusForbidden},
		"forged":                    {filesPath + id + "?s=forged", http.StatusForbidden},
		"another node's address":    {filesPath + other + "?" + sig, http.StatusNotFound}, // it carries none
		"a version of no such hash": {filesPath + id + "?v=0123456789abcdef0123456789abcdef01234567&" + sig, http.StatusNotFound},
		"not a node's id":           {filesPath + "..%2Fx?" + sig, http.StatusNotFound},
	} {
		if code, _, _ := tw.do("GET", x.path, nil, nil); code != x.want {
			t.Errorf("%s: %d, want %d", name, code, x.want)
		}
	}
	// A node that carries a file, with the signature of another's.
	pic, err := c.nodes.CreateFile(nodestore.New{Title: "Photo", Author: byBrain}, bytes.NewReader([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")), "png")
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := tw.do("GET", filesPath+pic.Node.Meta.ID+"?"+sig, nil, nil); code != http.StatusForbidden {
		t.Errorf("another node's signature: %d", code)
	}
	// A PDF is downloaded, never shown in the page's origin.
	pdf, err := c.nodes.CreateFile(nodestore.New{Title: "Contrat", Author: byBrain}, bytes.NewReader(tenPagePDF([]string{"un", "deux"})), "pdf")
	if err != nil {
		t.Fatal(err)
	}
	if code, _, h := tw.do("GET", c.nodeMedia(pdf.Node.Meta.ID).Src, nil, nil); code != http.StatusOK || h.Get("Content-Disposition") != "attachment" || h.Get("Content-Type") != "application/pdf" {
		t.Errorf("a PDF: %d %v", code, h)
	}
	// Without a session, nothing.
	anon := &http.Client{Transport: tw.hc.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := anon.Get(tw.srv.URL + f.Src)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent {
		t.Errorf("served without a session: %d", resp.StatusCode)
	}
}

// A node's file replaced: its page says which versions brought a file,
// an older version's page reaches the file it carried then (v), and the
// address of the file it carries stays the same while only its note
// changes.
func TestNodeFileVersions(t *testing.T) {
	tw, _ := graphWeb(t)
	c := tw.c
	first, second := tenPagePDF([]string{"brouillon"}), tenPagePDF([]string{"signé", "annexe"})
	d, err := c.nodes.CreateFile(nodestore.New{Title: "Contrat de location", Author: byBrain}, bytes.NewReader(first), "pdf")
	if err != nil {
		t.Fatal(err)
	}
	id := d.Node.Meta.ID
	src1 := c.nodeMedia(id).Src
	d, err = c.nodes.Change(id, d.Version.Hash, byBrain, func(n *nodefile.Node) error { return n.CodeBody("Le brouillon du 20 février.\n") })
	if err != nil {
		t.Fatal(err)
	}
	if c.nodeMedia(id).Src != src1 {
		t.Error("a note changed the file's address")
	}
	if _, err := c.nodes.SetFile(id, d.Version.Hash, byBrain, bytes.NewReader(second), "pdf", false); err != nil {
		t.Fatal(err)
	}
	cite := mustNode(t, c, nodestore.New{Title: "Déménagement", Body: "Voir [[Contrat de location#page=2]].\n"})

	p, err := tw.w.nodePageOf(id, 0, "fr")
	if err != nil {
		t.Fatal(err)
	}
	var brought []int
	for _, v := range p.Versions {
		if v.File {
			brought = append(brought, v.N)
		}
	}
	if len(p.Versions) != 3 || len(brought) != 2 || brought[0] != 1 || brought[1] != 3 {
		t.Fatalf("versions %+v", p.Versions)
	}
	if len(p.Cited) != 1 || p.Cited[0].ID != cite || p.Cited[0].Title != "Déménagement" {
		t.Errorf("cited %+v", p.Cited)
	}
	if _, now, _ := tw.do("GET", p.File.Src, nil, nil); now != string(second) {
		t.Error("the last version's file is not the one it carries")
	}
	// The address of the first file, from before, now names another file.
	if code, _, _ := tw.do("GET", src1, nil, nil); code != http.StatusForbidden {
		t.Errorf("the replaced file at its old address: %d", code)
	}

	// Its first version's page: the file it carried then, by its version.
	old, err := tw.w.nodePageOf(id, 1, "fr")
	if err != nil || old.File == nil || !strings.Contains(old.File.Src, "v=") {
		t.Fatalf("version 1: %v %+v", err, old.File)
	}
	code, then, h := tw.do("GET", old.File.Src, nil, nil)
	if code != http.StatusOK || then != string(first) || !strings.Contains(h.Get("Cache-Control"), "immutable") {
		t.Fatalf("version 1's file: %d %v", code, h)
	}
	// Its second version carried the same file: the same as the first's.
	if mid, _ := tw.w.nodePageOf(id, 2, "fr"); mid.File == nil || mid.File.Src != old.File.Src && !strings.Contains(mid.File.Src, "v=") {
		t.Errorf("version 2: %+v", mid.File)
	}
	// Another node's version is not one of its own.
	cd, _ := c.nodes.Read(cite, 0)
	u, _ := url.Parse(old.File.Src)
	q := u.Query()
	q.Set("v", cd.Version.Hash)
	if code, _, _ := tw.do("GET", u.Path+"?"+q.Encode(), nil, nil); code != http.StatusNotFound {
		t.Errorf("another node's version: %d", code)
	}
}
