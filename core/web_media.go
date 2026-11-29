package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// A node may carry a file (nodefile's file.go): its bytes in the nodes'
// files, its name in its front matter. The page gets it as an address of
// eriphe-core's own, signed for that node and that file,
//
//	GET /espace/media?u=file:<node>/<sha256>.<ext>&s=<signature>
//
// with a session: handleMedia streams it from the nodes' files while the
// node still carries it (a range asked is served: a video seeks), an
// image (never SVG, which the store refuses) shown inline, any other
// file downloaded: the page fetches a PDF's bytes and draws it itself
// (PdfView.tsx, with a bundled pdf.js), so a PDF never runs in the
// workspace's origin. Nothing is ever fetched from outside.
//
// A task's images. Most sites refuse being framed: to show a page, a task
// with a node captures it in its container (eriphe-capture, worker/base)
// and posts the image to its device, which relays it here with the
// device's secret and the task's id:
//
//	POST /v1/device/tasks/{id}/media?node=<id>   (device secret, the image as body)
//
// for the task's own node only. A PNG or a JPEG, sniffed from its bytes,
// captureMax at most: it becomes a file node under the task's node
// (nodestore.CreateFile), and its title is answered, which the task's page
// shows with ![[title]].

const (
	fileScheme = "file:"
	mediaPath  = "/espace/media"
	// captureMax is the most bytes of a task's captured image.
	captureMax = 20 << 20
)

// mediaKey signs the media addresses: made once a run, so an address
// lasts as long as eriphe-core.
var mediaKey = sync.OnceValue(func() []byte {
	k := make([]byte, 32)
	rand.Read(k)
	return k
})

func (c *core) mediaSign(u string) string {
	m := hmac.New(sha256.New, mediaKey())
	m.Write([]byte(u))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:18])
}

// nodeFileSrc is the address on eriphe-core of the file node id carries,
// as its front matter m names it; "" for a node that carries none.
func (c *core) nodeFileSrc(id string, m nodefile.Meta) string {
	if id == "" || !nodefile.ValidFileName(m.File) {
		return ""
	}
	at := fileScheme + id + "/" + m.File
	return mediaPath + "?" + url.Values{"u": {at}, "s": {c.mediaSign(at)}}.Encode()
}

// nodeMedia is how a page shows the file node id carries: its address,
// and whether it is an image; nil for a node that carries none.
func (c *core) nodeMedia(id string) *pageMedia {
	if c.nodes == nil || id == "" {
		return nil
	}
	d, err := c.nodes.Read(id, 0)
	if err != nil {
		return nil
	}
	return c.pageMediaOf(id, d.Node.Meta)
}

func (c *core) pageMediaOf(id string, m nodefile.Meta) *pageMedia {
	src := c.nodeFileSrc(id, m)
	if src == "" {
		return nil
	}
	kind := nodefile.FileType(m.File)
	return &pageMedia{Src: src, Image: nodefile.FileKind(kind) == "image", Type: kind}
}

// handleMedia is GET /espace/media: the file a node carries. 403 for an
// address eriphe-core did not sign, 404 for a file the node no longer
// carries, or whose bytes are not in the nodes' files.
func (w *web) handleMedia(rw http.ResponseWriter, r *http.Request, _ *session) {
	raw, sig := r.URL.Query().Get("u"), r.URL.Query().Get("s")
	if raw == "" || !hmac.Equal([]byte(sig), []byte(w.c.mediaSign(raw))) {
		http.Error(rw, "not an address of a node's file", http.StatusForbidden)
		return
	}
	at, _ := strings.CutPrefix(raw, fileScheme)
	id, name, _ := strings.Cut(at, "/")
	if w.c.nodes == nil {
		http.Error(rw, "no such file", http.StatusNotFound)
		return
	}
	f, m, err := w.c.nodes.NodeFile(id)
	if err != nil {
		http.Error(rw, "no such file", http.StatusNotFound)
		return
	}
	defer f.Close()
	if m.File != name {
		http.Error(rw, "the node carries another file now", http.StatusNotFound)
		return
	}
	kind := nodefile.FileType(name)
	h := rw.Header()
	h.Set("Content-Type", kind)
	h.Set("Cache-Control", "private, max-age=600")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if nodefile.FileKind(kind) == "image" {
		h.Set("Content-Disposition", "inline")
	} else {
		h.Set("Content-Disposition", "attachment") // downloaded, never run in the page's origin
	}
	http.ServeContent(rw, r, "", time.Time{}, f)
}

// imageType tells a PNG or a JPEG from its bytes, and its extension;
// anything else is refused, whatever its sender called it.
func imageType(data []byte) (string, string, bool) {
	switch t := http.DetectContentType(data); t {
	case "image/png":
		return t, "png", true
	case "image/jpeg":
		return t, "jpg", true
	}
	return "", "", false
}

// handleTaskMedia is POST /v1/device/tasks/{id}/media, for devices: an
// image a task gives its own node. It becomes a file node under that
// node, and its title is answered, which the task links (![[title]]).
func (c *core) handleTaskMedia(w http.ResponseWriter, r *http.Request) {
	device, ok := c.deviceFromRequest(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	t, err := c.store.task(r.PathValue("id"))
	if err != nil || t.Device != device || finished(t.State) {
		http.Error(w, "no such task on this device", http.StatusNotFound)
		return
	}
	node := c.taskNode(t.ID)
	if node == "" || c.nodes == nil {
		http.Error(w, "this task has no node to keep an image in", http.StatusForbidden)
		return
	}
	if asked := strings.TrimSpace(r.URL.Query().Get("node")); asked != node {
		http.Error(w, "an image goes to the task's own node, "+node+", only", http.StatusForbidden)
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, captureMax+1))
	if err != nil {
		http.Error(w, "the image could not be read", http.StatusBadRequest)
		return
	}
	if len(data) > captureMax {
		http.Error(w, "too large: "+humanSize(captureMax)+" at most", http.StatusRequestEntityTooLarge)
		return
	}
	kind, ext, ok := imageType(data)
	if !ok {
		http.Error(w, "a PNG or a JPEG only", http.StatusUnsupportedMediaType)
		return
	}
	lang := c.userLang()
	parent, err := c.nodes.Get(node)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	title := c.nodes.FreeTitle(truncate(fmt.Sprintf(tr(lang, "capture.title"), oneLine(parent.Title)), nodefile.TitleMax-4))
	// The image is a web page's: someone else's words; its title is code's,
	// from its node's, trusted as that one is.
	d, err := c.nodes.CreateFile(nodestore.New{Title: title, Parent: node, Description: fmt.Sprintf(tr(lang, "file.description.image"), parent.Title),
		External: true, TitleTrusted: !parent.TitleExternal(), OpenedBy: c.taskOrigin(t.ID, node), Author: c.taskAuthor(t.ID)}, bytes.NewReader(data), ext)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	log.Printf("node %s: image %s (%s) from task %s, as file node %s", node, d.Node.Meta.File, humanSize(int64(len(data))), t.ID, d.Node.Meta.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"node": d.Node.Meta.ID, "title": title, "type": kind, "size": len(data),
		"note": "Kept as a node of its own under yours; show it in your page with ![[" + title + "]] on a line of its own.",
	})
}
