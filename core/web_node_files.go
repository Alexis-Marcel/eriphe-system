package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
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
//	GET /espace/files/<node>?s=<signature>            the file it carries now
//	GET /espace/files/<node>?v=<hash>&s=<signature>   the one a version carried
//
// with a session. The signature is the node's and its file's name (the
// file's SHA-256): an address stays the same while the bytes do, whatever
// else the node's versions change (a note edited does not reload a video),
// and v, the commit of one of the node's versions (its .md's history),
// only says where to read the name: an address names one file of one node,
// nothing else. handleNodeFile streams it from the nodes' files with
// http.ServeContent (a range asked is served: a video seeks), its bytes
// never run in the workspace's origin: their own media type, never
// sniffed, under a sandbox CSP; an image, a recording or a video inline,
// any other file (a PDF, a text) downloaded: the page fetches a PDF's or
// a text's bytes and draws them itself (PdfView.tsx, with a bundled
// pdf.js). Nothing is ever fetched from outside.

const filesPath = "/espace/files/"

func (w *web) nodeFileRoutes(mux *webMux) {
	mux.Handle("GET "+filesPath+"{id}", w.auth(w.handleNodeFile))
}

// fileKey signs the files' addresses: made once a run, so an address
// lasts as long as eriphe-core.
var fileKey = sync.OnceValue(func() []byte {
	k := make([]byte, 32)
	rand.Read(k)
	return k
})

// fileSign is the signature of node id's file name.
func fileSign(id, name string) string {
	m := hmac.New(sha256.New, fileKey())
	m.Write([]byte(id + "/" + name))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:18])
}

// nodeFileSrc is the address on eriphe-core of the file name node id
// carries; v, the commit of the version that names it when the node
// carries another file now ("" for the one it carries).
func nodeFileSrc(id, name, v string) string {
	q := url.Values{"s": {fileSign(id, name)}}
	if v != "" {
		q.Set("v", v)
	}
	return filesPath + id + "?" + q.Encode()
}

// pageMedia is a file a node carries: its address on eriphe-core, what it
// is (image, pdf, audio, video, text: nodefile.FileKind), its media type,
// its extension (a download's name) and its size in bytes.
type pageMedia struct {
	Src   string `json:"src"`
	Image bool   `json:"image"`
	Kind  string `json:"kind"`
	Type  string `json:"type,omitempty"`
	Ext   string `json:"ext,omitempty"`
	Size  int64  `json:"size,omitempty"`
}

// mediaOf is how a page shows the file m names, of node id; v as
// nodeFileSrc takes it. Nil for a node that carries none.
func mediaOf(id string, m nodefile.Meta, v string) *pageMedia {
	if id == "" || !nodefile.ValidFileName(m.File) {
		return nil
	}
	kind := nodefile.FileType(m.File)
	ext := m.File[strings.LastIndexByte(m.File, '.')+1:]
	return &pageMedia{Src: nodeFileSrc(id, m.File, v), Image: nodefile.FileKind(kind) == "image", Kind: nodefile.FileKind(kind), Type: kind, Ext: ext, Size: m.FileSize}
}

// nodeMedia is the file node id carries now; nil for a node that carries
// none.
func (c *core) nodeMedia(id string) *pageMedia {
	if c.nodes == nil || id == "" {
		return nil
	}
	d, err := c.nodes.Read(id, 0)
	if err != nil {
		return nil
	}
	return mediaOf(id, d.Node.Meta, "")
}

// docMedia is the file d, a version of node id, carries: addressed by
// that version only when the node carries another file now.
func (c *core) docMedia(id string, d *nodestore.Doc) *pageMedia {
	v := ""
	if d.Version.N != d.Last {
		if cur, err := c.nodes.Read(id, 0); err != nil || cur.Node.Meta.File != d.Node.Meta.File {
			v = d.Version.Hash
		}
	}
	return mediaOf(id, d.Node.Meta, v)
}

// fileMetaAt is node id's front matter at the version made by commit v,
// or at its last version when v is "".
func (c *core) fileMetaAt(id, v string) (nodefile.Meta, bool) {
	n := 0
	if v != "" {
		vs, err := c.nodes.Versions(id)
		if err != nil {
			return nodefile.Meta{}, false
		}
		for _, x := range vs {
			if x.Hash == v {
				n = x.N
				break
			}
		}
		if n == 0 {
			return nodefile.Meta{}, false
		}
	}
	d, err := c.nodes.Read(id, n)
	if err != nil {
		return nodefile.Meta{}, false
	}
	return d.Node.Meta, true
}

// handleNodeFile is GET /espace/files/{id}: the file a node carries, or
// carried at a version (v). 404 for a node, a version or a file that is
// not there; 403 for an address eriphe-core did not sign for that file.
func (w *web) handleNodeFile(rw http.ResponseWriter, r *http.Request, _ *session) {
	id, v, sig := r.PathValue("id"), r.URL.Query().Get("v"), r.URL.Query().Get("s")
	if w.c.nodes == nil || !nodefile.IDOK(id) {
		http.Error(rw, "no such file", http.StatusNotFound)
		return
	}
	m, ok := w.c.fileMetaAt(id, v)
	if !ok || !nodefile.ValidFileName(m.File) {
		http.Error(rw, "no such file", http.StatusNotFound)
		return
	}
	if sig == "" || !hmac.Equal([]byte(sig), []byte(fileSign(id, m.File))) {
		http.Error(rw, "not an address of this node's file", http.StatusForbidden)
		return
	}
	f, _, err := w.c.nodes.OpenBytes(m.File)
	if err != nil {
		http.Error(rw, "no such file", http.StatusNotFound)
		return
	}
	defer f.Close()
	kind := nodefile.FileType(m.File)
	h := rw.Header()
	h.Set("Content-Type", kind)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	// The bytes of a name never change: the name is their tag, and an
	// older version's address is the same file for good.
	h.Set("ETag", `"`+strings.TrimSuffix(m.File, m.File[strings.LastIndexByte(m.File, '.'):])+`"`)
	if v != "" {
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "private, no-cache")
	}
	switch nodefile.FileKind(kind) {
	case "image", "audio", "video":
		h.Set("Content-Disposition", "inline")
	default:
		h.Set("Content-Disposition", "attachment") // downloaded, never run in the page's origin
	}
	http.ServeContent(rw, r, "", time.Time{}, f)
}
