package main

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// A task's files (#829). Tasks transform files (FFmpeg, a script, a page
// captured); eriphe-core only keeps them, as file nodes. A worker task
// with a node of its own (eriphe-nodes) reads a node's file and makes one
// in its container with eriphe-file (worker/base), which talks to its
// device with the task's secret; the device relays to eriphe-core with
// its own secret and the task's id:
//
//	POST /v1/device/tasks/{id}/files?ext=&title=&description=&tags=&parent=   a new file node
//	POST /v1/device/tasks/{id}/files?ext=&capture=<url>[&parent=]             a page it captured
//	POST /v1/device/tasks/{id}/files?ext=&replace=<node>                      new content for a node
//	GET  /v1/device/tasks/{id}/files/{node}[?archived=1]                      a node's file
//
// the file as the body, both ways, streamed: never whole in memory, past
// the store's limit (nodestore.MaxFileBytes, 500 MiB) refused. It never
// goes through a model, nor through the MCP SDK and its request limit.
//
// The rules are node_read's and node_write's for a task (task_nodes.go,
// task_write.go):
//   - a new node goes under a node where the task works (writable), its
//     own when it names none, by the task's author; a node it replaces
//     the content of is one where it works, its old content kept in its
//     history (SetFile);
//   - what a task tainted now puts is external; a page it captured always
//     is (a web page's image, whoever asked for it);
//   - it gets the file of any node, not an archived one unless it asks,
//     and an external one taints it before the first byte (taskRead).
//
// Everything is checked before the body is read: refused, nothing is
// stored (the nodes' files are never deleted).

// fileTask is the task a device asks for, with a node of its own; false
// once an error is written.
func (c *core) fileTask(w http.ResponseWriter, r *http.Request) (*TaskRow, nodeWriter, bool) {
	device, ok := c.deviceFromRequest(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return nil, nodeWriter{}, false
	}
	t, err := c.store.task(r.PathValue("id"))
	if err != nil || t.Device != device || finished(t.State) {
		http.Error(w, "no such task on this device", http.StatusNotFound)
		return nil, nodeWriter{}, false
	}
	node := c.taskNode(t.ID)
	if node == "" || c.nodes == nil {
		http.Error(w, "this task has no node: its files are nodes of the graph", http.StatusForbidden)
		return nil, nodeWriter{}, false
	}
	return t, nodeWriter{task: t.ID, node: node, author: c.taskAuthor(t.ID)}, true
}

// fileExt is the extension a put names, as the store knows it; false for
// a type it does not keep.
func fileExt(raw string) (string, bool) {
	ext := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "."))
	if ext == "jpeg" {
		ext = "jpg"
	}
	return ext, slices.Contains(nodestore.BytesExts, ext)
}

// fileError writes a store's refusal of a file: too large, not what its
// extension says, a stale version.
func fileError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, nodestore.ErrTooLarge):
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
	case errors.Is(err, nodestore.ErrConflict), errors.Is(err, nodestore.ErrArchived):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// handleTaskFilePut is POST /v1/device/tasks/{id}/files: a file from a
// task, a new node or new content for one.
func (c *core) handleTaskFilePut(w http.ResponseWriter, r *http.Request) {
	t, wr, ok := c.fileTask(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	ext, ok := fileExt(q.Get("ext"))
	if !ok {
		http.Error(w, "a file of one of these types: "+strings.Join(nodestore.BytesExts, ", "), http.StatusUnsupportedMediaType)
		return
	}
	if max := c.nodes.MaxFileBytes(); r.ContentLength > max {
		http.Error(w, "too large: "+humanSize(max)+" at most", http.StatusRequestEntityTooLarge)
		return
	}
	tainted := c.writeTaint(t.ID) != ""
	if id := strings.TrimSpace(q.Get("replace")); id != "" {
		c.replaceTaskFile(w, r, t, wr, id, ext, tainted)
		return
	}
	parent, err := c.writable(wr, q.Get("parent"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	nw := nodestore.New{Parent: parent, External: tainted, OpenedBy: c.taskOrigin(t.ID, parent), Author: wr.author}
	if page := strings.TrimSpace(q.Get("capture")); page != "" {
		if ext != "png" && ext != "jpg" {
			http.Error(w, "a capture is a PNG or a JPEG", http.StatusUnsupportedMediaType)
			return
		}
		if err := c.captureNode(&nw, page, tainted); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	} else {
		nw.Title = strings.TrimSpace(q.Get("title"))
		nw.Description = oneLine(q.Get("description"))
		if nw.Title == "" || nw.Description == "" {
			http.Error(w, "a title and a description are needed: what the file is, in one line (« Le Reel du lundi, 42 s »)", http.StatusBadRequest)
			return
		}
		for _, tag := range strings.Split(q.Get("tags"), ",") {
			if tag = strings.TrimSpace(tag); tag != "" {
				nw.Tags = append(nw.Tags, tag)
			}
		}
	}
	// A node a link names by its title opens that one: another title when
	// it is taken.
	nw.Title = c.nodes.FreeTitle(truncate(nw.Title, nodefile.TitleMax-4))
	if err := c.nodes.Check(nw); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	d, err := c.nodes.CreateFile(nw, r.Body, ext)
	if err != nil {
		fileError(w, err)
		return
	}
	m := d.Node.Meta
	log.Printf("node %s: file %s (%s) from task %s, under %s", m.ID, m.File, humanSize(m.FileSize), t.ID, parent)
	writeJSON(w, http.StatusOK, map[string]any{
		"node": m.ID, "title": m.Title, "parent": parent, "type": m.FileType, "size": m.FileSize, "external": m.External,
		"note": "A node of its own under " + parent + "; show it in a page with ![[" + m.Title + "]] on a line of its own.",
	})
}

// replaceTaskFile gives node id, one where the task works, the file the
// request carries, on its last version: its old file stays in its
// history.
func (c *core) replaceTaskFile(w http.ResponseWriter, r *http.Request, t *TaskRow, wr nodeWriter, id, ext string, tainted bool) {
	id, err := c.writable(wr, id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	cur, err := c.nodes.Read(id, 0)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	d, err := c.nodes.SetFile(id, cur.Version.Hash, wr.author, r.Body, ext, tainted)
	if err != nil {
		fileError(w, err)
		return
	}
	m := d.Node.Meta
	log.Printf("node %s: file %s (%s) from task %s, in place of %q", id, m.File, humanSize(m.FileSize), t.ID, cur.Node.Meta.File)
	writeJSON(w, http.StatusOK, map[string]any{
		"node": id, "title": m.Title, "version": d.Version.N, "type": m.FileType, "size": m.FileSize, "external": m.External,
	})
}

// captureNode names a page's capture: « Capture · example.org/docs » from
// its address when it is short and plain, else from the node it goes
// under. Always external: a web page's image. Its title is code's, from
// the address the task asked for (trusted when the task is not tainted)
// or from its parent's (trusted as that one is).
func (c *core) captureNode(nw *nodestore.New, page string, tainted bool) error {
	u, err := url.Parse(page)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("capture: the page's http(s) address")
	}
	lang := c.userLang()
	parent, err := c.nodes.Get(nw.Parent)
	if err != nil {
		return err
	}
	nw.External = true
	nw.Description = truncate(fmt.Sprintf(tr(lang, "capture.description"), u.Redacted()), 300)
	if name := pageName(u); name != "" {
		nw.Title, nw.TitleTrusted = fmt.Sprintf(tr(lang, "capture.title"), name), !tainted
	} else {
		nw.Title, nw.TitleTrusted = fmt.Sprintf(tr(lang, "capture.title"), oneLine(parent.Title)), !parent.TitleExternal()
	}
	return nil
}

// pageNameMax is the longest page address a capture is named by.
const pageNameMax = 60

// pageName is a page's address as a capture's title says it, when it is
// plain: its host without www., and its path; "" when it has a query,
// credentials, an escape, or is long.
func pageName(u *url.URL) string {
	if u.RawQuery != "" || u.User != nil {
		return ""
	}
	name := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.") + strings.TrimSuffix(u.EscapedPath(), "/")
	if name == "" || len(name) > pageNameMax || strings.ContainsAny(name, "%[]") {
		return ""
	}
	for _, r := range name {
		if r < '!' || r > '~' {
			return ""
		}
	}
	return name
}

// handleTaskFileGet is GET /v1/device/tasks/{id}/files/{node}: the file
// a node carries, for a task, as node_read gives a task a node.
func (c *core) handleTaskFileGet(w http.ResponseWriter, r *http.Request) {
	t, wr, ok := c.fileTask(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("node"))
	sum, err := c.nodes.Get(id)
	if errors.Is(err, nodestore.ErrNotFound) {
		http.Error(w, "no node "+id+": node_find finds it", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !sum.Archived.IsZero() && id != wr.node && r.URL.Query().Get("archived") != "1" {
		http.Error(w, "node "+id+" is archived: get it with --archived only if your work needs it", http.StatusForbidden)
		return
	}
	d, err := c.nodes.Read(id, 0)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	f, m, err := c.nodes.NodeFile(id)
	switch {
	case errors.Is(err, nodestore.ErrNoFile):
		http.Error(w, "node "+id+" carries no file: node_read reads its page", http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	defer f.Close()
	external := nodeExternal(d.Node) || sum.External
	if external {
		c.taskRead(t.ID, nodeRef(id)) // its bytes may be someone else's
	}
	h := w.Header()
	h.Set("Content-Type", m.FileType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s%s"`, id, path.Ext(m.File)))
	if external {
		h.Set("Eriphe-External", "1")
	}
	http.ServeContent(w, r, "", time.Time{}, f)
}
