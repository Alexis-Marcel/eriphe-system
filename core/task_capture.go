package main

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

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
// shows with ![[title]] (served by web_node_files.go).

// captureMax is the most bytes of a task's captured image.
const captureMax = 20 << 20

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
