package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// capturedPNG is the start of a PNG: enough for its type to be sniffed.
var capturedPNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")

// taskFilesCore is a graph with a device, "pc", and a running task on it,
// t-file, whose node is "Prod"; its routes for tasks' files are served
// as eriphe-core serves them, to stream.
type taskFilesCore struct {
	tw   *testWeb
	c    *core
	node string // t-file's node
	srv  *httptest.Server
}

func newTaskFiles(t *testing.T) *taskFilesCore {
	t.Helper()
	tw, _ := graphWeb(t)
	c := tw.c
	c.store.registerDevice("pc", hashSecret("device-secret"))
	node := mustNode(t, c, nodestore.New{Title: "Prod", Description: "Le montage du Reel"})
	c.store.insertTask(&TaskRow{ID: "t-file", Kind: "worker", Runtime: "claude-code", State: stateRunning, Device: "pc"})
	if _, err := c.store.db.Exec(`INSERT INTO task_nodes (task, node) VALUES ('t-file', ?)`, node); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/device/tasks/{id}/files", c.handleTaskFilePut)
	mux.HandleFunc("GET /v1/device/tasks/{id}/files/{node}", c.handleTaskFileGet)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &taskFilesCore{tw: tw, c: c, node: node, srv: srv}
}

// put posts a task's file as its device relays it.
func (f *taskFilesCore) put(t *testing.T, task, secret string, q url.Values, body io.Reader) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("POST", f.srv.URL+"/v1/device/tasks/"+task+"/files?"+q.Encode(), body)
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Eriphe-Device", "pc")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	if json.Unmarshal(raw, &out) != nil {
		out["error"] = strings.TrimSpace(string(raw))
	}
	return resp.StatusCode, out
}

// get asks a node's file for a task, as its device relays it.
func (f *taskFilesCore) get(t *testing.T, task, node, query string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", f.srv.URL+"/v1/device/tasks/"+task+"/files/"+node+query, nil)
	req.Header.Set("Authorization", "Bearer device-secret")
	req.Header.Set("Eriphe-Device", "pc")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func fileQuery(kv ...string) url.Values {
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	return q
}

// A task puts a file: a node of its own under a node where it works, by
// its author, refused before a byte is stored when anything is wrong; it
// gets back the same bytes, and gives the node new content, the old one
// kept in its history.
func TestTaskFilePutGet(t *testing.T) {
	f := newTaskFiles(t)
	c := f.c
	c.store.insertTask(&TaskRow{ID: "t-none", Kind: "worker", Runtime: "claude-code", State: stateRunning, Device: "pc"})
	elsewhere := mustNode(t, c, nodestore.New{Title: "Ailleurs"})
	video := mp4Bytes(10_000)
	reel := fileQuery("ext", "mp4", "title", "Reel du lundi", "description", "Le Reel de 42 s.", "tags", "reel, video")

	for _, x := range []struct {
		name, task, secret string
		q                  url.Values
		body               []byte
		want               int
	}{
		{"wrong secret", "t-file", "wrong", reel, video, http.StatusUnauthorized},
		{"unknown task", "t-nope", "device-secret", reel, video, http.StatusNotFound},
		{"no node", "t-none", "device-secret", reel, video, http.StatusForbidden},
		{"unknown type", "t-file", "device-secret", fileQuery("ext", "exe", "title", "x", "description", "y"), video, http.StatusUnsupportedMediaType},
		{"no description", "t-file", "device-secret", fileQuery("ext", "mp4", "title", "Reel"), video, http.StatusBadRequest},
		{"bad tag", "t-file", "device-secret", fileQuery("ext", "mp4", "title", "Reel", "description", "y", "tags", "a b"), video, http.StatusBadRequest},
		{"not what it says", "t-file", "device-secret", reel, capturedPNG, http.StatusBadRequest},
	} {
		if code, out := f.put(t, x.task, x.secret, x.q, bytes.NewReader(x.body)); code != x.want {
			t.Errorf("%s: %d %v, want %d", x.name, code, out, x.want)
		}
	}
	// Said too large: refused before its first byte.
	req := httptest.NewRequest("POST", "/v1/device/tasks/t-file/files?"+reel.Encode(), strings.NewReader("x"))
	req.SetPathValue("id", "t-file")
	req.Header.Set("Authorization", "Bearer device-secret")
	req.Header.Set("Eriphe-Device", "pc")
	req.ContentLength = c.nodes.MaxFileBytes() + 1
	rec := httptest.NewRecorder()
	c.handleTaskFilePut(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("said too large: %d", rec.Code)
	}
	// Nothing refused was stored, nor made.
	if kids, _ := c.nodes.Children(f.node); len(kids) != 0 {
		t.Fatalf("refused puts made %v", kids)
	}

	code, out := f.put(t, "t-file", "device-secret", reel, bytes.NewReader(video))
	if code != http.StatusOK {
		t.Fatalf("put: %d %v", code, out)
	}
	id, _ := out["node"].(string)
	sum, err := c.nodes.Get(id)
	if err != nil || sum.Parent != f.node || sum.External || out["title"] != "Reel du lundi" || out["type"] != "video/mp4" {
		t.Fatalf("its node %+v %v %v", sum, err, out)
	}
	d, _ := c.nodes.Read(id, 0)
	if tags := d.Node.Meta.Tags(); !slices.Equal(tags, []string{"reel", "video"}) || d.Node.Meta.Description != "Le Reel de 42 s." || c.firstAuthor(id) != "task:t-file" {
		t.Fatalf("tags %v, description %q, author %q", tags, d.Node.Meta.Description, c.firstAuthor(id))
	}
	// The same title again takes another.
	if _, again := f.put(t, "t-file", "device-secret", reel, bytes.NewReader(video)); again["title"] != "Reel du lundi 2" {
		t.Errorf("again: %v", again)
	}

	// Got back: the same bytes, its type.
	resp := f.get(t, "t-file", id, "")
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(got, video) || resp.Header.Get("Content-Type") != "video/mp4" ||
		resp.Header.Get("Content-Disposition") != `attachment; filename="`+id+`.mp4"` {
		t.Fatalf("get: %d (%d bytes) %v", resp.StatusCode, len(got), resp.Header)
	}

	// New content: a new version naming it, the old one in the history.
	second := mp4Bytes(20_000)
	code, out = f.put(t, "t-file", "device-secret", fileQuery("ext", "mp4", "replace", id), bytes.NewReader(second))
	if code != http.StatusOK || out["version"] != float64(2) {
		t.Fatalf("replace: %d %v", code, out)
	}
	resp = f.get(t, "t-file", id, "")
	if got, _ = io.ReadAll(resp.Body); !bytes.Equal(got, second) {
		t.Fatalf("after replace: %d bytes", len(got))
	}
	if v1, err := c.nodes.Read(id, 1); err != nil || v1.Node.Meta.File != d.Node.Meta.File {
		t.Fatalf("its first version %v", err)
	} else if old, _, err := c.nodes.OpenBytes(v1.Node.Meta.File); err != nil {
		t.Fatalf("the old file: %v", err)
	} else {
		b, _ := io.ReadAll(old)
		old.Close()
		if !bytes.Equal(b, video) {
			t.Fatal("the old file changed")
		}
	}

	// Once it read someone else's words, it keeps to where it works
	// (task_write.go): no file elsewhere.
	c.taskRead("t-file", "web")
	for name, q := range map[string]url.Values{
		"not where it works": fileQuery("ext", "mp4", "title", "Reel", "description", "y", "parent", elsewhere),
		"replace elsewhere":  fileQuery("ext", "mp4", "replace", elsewhere),
	} {
		if code, out := f.put(t, "t-file", "device-secret", q, bytes.NewReader(video)); code != http.StatusForbidden {
			t.Errorf("%s, tainted: %d %v, want 403", name, code, out)
		}
	}
}

// A task gets only what node_read gives it: no unknown node, no archived
// one unless it asks, nothing from a node without a file; an external
// node's file taints it before it is given.
func TestTaskFileGetRules(t *testing.T) {
	f := newTaskFiles(t)
	c := f.c
	plain := mustNode(t, c, nodestore.New{Title: "Note"})
	mkFile := func(nw nodestore.New) string {
		nw.Author = byBrain
		d, err := c.nodes.CreateFile(nw, bytes.NewReader(capturedPNG), "png")
		if err != nil {
			t.Fatal(err)
		}
		return d.Node.Meta.ID
	}
	gone := mkFile(nodestore.New{Title: "Ancienne photo"})
	if err := c.nodes.Archive(gone, byBrain); err != nil {
		t.Fatal(err)
	}
	mail := mkFile(nodestore.New{Title: "Pièce jointe", External: true})

	for _, x := range []struct {
		name, node, query string
		want              int
	}{
		{"unknown", "nope", "", http.StatusNotFound},
		{"no file", plain, "", http.StatusNotFound},
		{"archived", gone, "", http.StatusForbidden},
		{"archived, asked", gone, "?archived=1", http.StatusOK},
	} {
		if resp := f.get(t, "t-file", x.node, x.query); resp.StatusCode != x.want {
			t.Errorf("%s: %d, want %d", x.name, resp.StatusCode, x.want)
		}
	}
	if taint := c.taskTaint("t-file"); len(taint) != 0 {
		t.Fatalf("tainted by its own reads: %v", taint)
	}
	resp := f.get(t, "t-file", mail, "")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Eriphe-External") != "1" {
		t.Fatalf("external: %d %v", resp.StatusCode, resp.Header)
	}
	if taint := c.taskTaint("t-file"); !slices.Contains(taint, nodeRef(mail)) {
		t.Fatalf("an external file does not taint: %v", taint)
	}
	// A task that is over gets nothing.
	c.store.db.Exec(`UPDATE tasks SET state = ? WHERE id = 't-file'`, stateStopped)
	if resp := f.get(t, "t-file", mail, ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("finished task: %d", resp.StatusCode)
	}
}

// What a tainted task puts is external, new or replaced; a capture always
// is, named by its page's address when it is plain.
func TestTaskFileExternal(t *testing.T) {
	f := newTaskFiles(t)
	c := f.c
	code, out := f.put(t, "t-file", "device-secret", fileQuery("ext", "png", "capture", "https://www.example.org/docs/"), bytes.NewReader(capturedPNG))
	if code != http.StatusOK || out["title"] != "Capture · example.org/docs" || out["external"] != true {
		t.Fatalf("capture: %d %v", code, out)
	}
	sum, _ := c.nodes.Get(out["node"].(string))
	if !sum.External || sum.TitleExternal() || sum.Parent != f.node {
		t.Fatalf("capture node %+v", sum)
	}
	// Embedded by its title, as the answer says, the page shows it.
	shot := out["title"].(string)
	d, _ := c.nodes.Read(f.node, 0)
	if _, err := c.nodes.Change(f.node, d.Version.Hash, "task:t-file", func(n *nodefile.Node) error { return n.AuthorBody("![[" + shot + "]]\n") }); err != nil {
		t.Fatal(err)
	}
	p, err := f.tw.w.nodePageOf(f.node, 0, "fr")
	if ref := p.Refs[shot]; err != nil || ref.ID != out["node"] || ref.File == nil || !ref.File.Image {
		t.Fatalf("capture embedded: refs %+v %v", p.Refs, err)
	}
	// An address that is not plain: named by its node, as before.
	if _, out := f.put(t, "t-file", "device-secret", fileQuery("ext", "png", "capture", "https://example.org/search?q=x"), bytes.NewReader(capturedPNG)); out["title"] != "Capture · Prod" {
		t.Errorf("capture of a query: %v", out)
	}
	if code, _ := f.put(t, "t-file", "device-secret", fileQuery("ext", "mp4", "capture", "https://example.org/"), bytes.NewReader(mp4Bytes(10))); code != http.StatusUnsupportedMediaType {
		t.Errorf("a capture that is not an image: %d", code)
	}
	// Its own put, untainted: not external.
	code, out = f.put(t, "t-file", "device-secret", fileQuery("ext", "mp4", "title", "Reel", "description", "Le Reel"), bytes.NewReader(mp4Bytes(10)))
	reel, _ := out["node"].(string)
	if code != http.StatusOK || out["external"] != false {
		t.Fatalf("untainted put: %d %v", code, out)
	}

	c.taskRead("t-file", "WebFetch") // it read the web
	code, out = f.put(t, "t-file", "device-secret", fileQuery("ext", "mp4", "title", "Reel tiré du web", "description", "Un Reel"), bytes.NewReader(mp4Bytes(10)))
	if code != http.StatusOK || out["external"] != true {
		t.Fatalf("tainted put: %d %v", code, out)
	}
	if sum, _ := c.nodes.Get(out["node"].(string)); !sum.External || !sum.TitleExternal() {
		t.Fatalf("tainted node %+v", sum)
	}
	if code, out = f.put(t, "t-file", "device-secret", fileQuery("ext", "mp4", "replace", reel), bytes.NewReader(mp4Bytes(20))); code != http.StatusOK || out["external"] != true {
		t.Fatalf("tainted replace: %d %v", code, out)
	}
	// A capture's title from its address is the task's: not trusted once
	// it is tainted.
	_, out = f.put(t, "t-file", "device-secret", fileQuery("ext", "png", "capture", "https://example.org/a"), bytes.NewReader(capturedPNG))
	if sum, _ := c.nodes.Get(out["node"].(string)); !sum.TitleExternal() {
		t.Errorf("tainted capture title trusted: %+v", sum)
	}
}

// fakeMP4 is a stream of n bytes that sniffs as an MP4, made as it is
// read: never whole in memory.
type fakeMP4 struct {
	n, off int64
}

var fakeMP4Head = []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom")

func (r *fakeMP4) Read(p []byte) (int, error) {
	if r.off >= r.n {
		return 0, io.EOF
	}
	if int64(len(p)) > r.n-r.off {
		p = p[:r.n-r.off]
	}
	for i := range p {
		at := r.off + int64(i)
		if at < int64(len(fakeMP4Head)) {
			p[i] = fakeMP4Head[at]
		} else {
			p[i] = byte(at * 31 >> 7)
		}
	}
	r.off += int64(len(p))
	return len(p), nil
}

// allocated is the bytes allocated so far by the process.
func allocated() uint64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.TotalAlloc
}

// A 200 MiB file streams through eriphe-core both ways: put into the
// nodes' files and got back, the same bytes, with memory bounded far
// below the file's size.
func TestTaskFileStreamed(t *testing.T) {
	if testing.Short() {
		t.Skip("200 MiB through eriphe-core")
	}
	f := newTaskFiles(t)
	const size = 200 << 20
	const most = 32 << 20 // allocated at most, each way

	want := sha256.New()
	io.Copy(want, &fakeMP4{n: size})

	before := allocated()
	// Without a length: chunked, as a stream is sent.
	code, out := f.put(t, "t-file", "device-secret", fileQuery("ext", "mp4", "title", "Long", "description", "Un long film"), io.NopCloser(&fakeMP4{n: size}))
	if code != http.StatusOK || out["size"] != float64(size) {
		t.Fatalf("put: %d %v", code, out)
	}
	if n := allocated() - before; n > most {
		t.Fatalf("put allocated %d MiB for a %d MiB file", n>>20, size>>20)
	}

	before = allocated()
	resp := f.get(t, "t-file", out["node"].(string), "")
	got := sha256.New()
	n, err := io.Copy(got, resp.Body)
	if err != nil || n != size || !bytes.Equal(got.Sum(nil), want.Sum(nil)) {
		t.Fatalf("get: %d bytes, %v, same: %v", n, err, bytes.Equal(got.Sum(nil), want.Sum(nil)))
	}
	if a := allocated() - before; a > most {
		t.Fatalf("get allocated %d MiB for a %d MiB file", a>>20, size>>20)
	}
}

// End to end: a task puts an MP4, its node's page links it, and the
// workspace serves it with ranges, as a video seeks.
func TestTaskFileMP4Served(t *testing.T) {
	f := newTaskFiles(t)
	c, tw := f.c, f.tw
	video := mp4Bytes(64 << 10)
	code, out := f.put(t, "t-file", "device-secret", fileQuery("ext", "mp4", "title", "Reel du lundi", "description", "Le Reel de 42 s."), bytes.NewReader(video))
	if code != http.StatusOK {
		t.Fatalf("put: %d %v", code, out)
	}
	title := out["title"].(string)
	d, _ := c.nodes.Read(f.node, 0)
	if _, err := c.nodes.Change(f.node, d.Version.Hash, "task:t-file", func(n *nodefile.Node) error { return n.AuthorBody("![[" + title + "]]\n") }); err != nil {
		t.Fatal(err)
	}
	p, err := tw.w.nodePageOf(f.node, 0, "fr")
	ref := p.Refs[title]
	if err != nil || ref.ID != out["node"] || ref.File == nil || ref.File.Kind != "video" {
		t.Fatalf("page refs %+v %v", p.Refs, err)
	}
	code, part, h := tw.do("GET", ref.File.Src, nil, map[string]string{"Range": "bytes=1000-1999"})
	if code != http.StatusPartialContent || part != string(video[1000:2000]) || h.Get("Content-Type") != "video/mp4" ||
		h.Get("Content-Range") != "bytes 1000-1999/"+strconv.Itoa(len(video)) {
		t.Fatalf("range: %d (%d bytes) %v", code, len(part), h)
	}
}
