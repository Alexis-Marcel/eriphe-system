package nodestore

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
)

const (
	oldPhoto  = "med_0123456789abcdef0123456789abcdef.png"
	oldTicket = "med_11111111111111111111111111111111.pdf"
	oldLoose  = "med_66666666666666666666666666666666.png"
	oldBad    = "med_77777777777777777777777777777777.png"
	oldOrphan = "med_88888888888888888888888888888888.jpg"
)

var (
	oldPNG = []byte("\x89PNG\r\n\x1a\nune chemise")
	oldPDF = []byte("%PDF-1.4\nun ticket\n%%EOF\n")
	oldJPG = []byte("\xff\xd8\xff\xe0orphelin")
)

// oldGraph commits a graph of format 4, as an older Eriphe left it:
// a node naming its media in a property, a list and its page, with one
// more in its folder it does not name; an archived external node with a
// photo; a node whose media is not what its name says; a folder whose
// node is no more.
func oldGraph(t *testing.T, s *Store) map[string][]byte {
	t.Helper()
	files := map[string][]byte{
		"chemise-c1.md": []byte("---\nformat: 4\nid: c1\ntitle: Chemise bleue\ngoal: La chemise, pour la retrouver.\ncreated: 2026-11-01T09:00:00Z\n" +
			"opened_by:\n  by: user\n  msg: 4\nphoto: media:" + oldPhoto + "\nscans: [\"media:" + oldTicket + "\"]\n---\n" +
			"La chemise.\n\n![La chemise de face](media:" + oldPhoto + ")\n\nLe [ticket](media:" + oldTicket + ").\n"),
		"vieux-c2.md":           []byte("---\nformat: 4\nid: c2\ntitle: Vieux\ncreated: 2026-11-01T09:00:00Z\narchived: 2026-11-10T09:00:00Z\nexternal: true\nfile: mon fichier\ncover: media:" + oldPhoto + "\n---\nVieux.\n"),
		"casse-c3.md":           []byte("---\nformat: 4\nid: c3\ntitle: Cassé\ngoal: Un but.\ncreated: 2026-11-01T09:00:00Z\nphoto: media:" + oldBad + "\n---\nCassé.\n"),
		"files/c1/" + oldPhoto:  oldPNG,
		"files/c1/" + oldTicket: oldPDF,
		"files/c1/" + oldLoose:  oldPNG,
		"files/c2/" + oldPhoto:  oldPNG,
		"files/c3/" + oldBad:    []byte("not a png at all"),
		"files/zz/" + oldOrphan: oldJPG,
	}
	// The media committed one by one, as format 4 kept them.
	for name, data := range files {
		if strings.HasPrefix(name, "files/") {
			if _, err := s.commit("file "+name, "brain", s.opts.Now(), []change{{path: name, data: data}}, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The nodes, each its first version, the index not told: it is behind
	// the repository at the next start, as after a stop.
	for name, data := range files {
		if !strings.HasPrefix(name, "files/") {
			id := strings.TrimSuffix(name[strings.LastIndexByte(name, '-')+1:], ".md")
			if _, err := s.commit("create "+id, "brain", s.opts.Now(), []change{{path: name, data: data}}, []stamp{{id, 1}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	return files
}

// Format 4 → 5 at start: every media is copied into the nodes' files and
// becomes a file node, linked from its old node, goal renamed; nothing is
// removed from the repository; a media the store refuses leaves its node
// unconverted and reported; started again, nothing changes; a stop after
// the file nodes were committed converts the old node alone.
func TestMediaBecomeFileNodes(t *testing.T) {
	for _, rebuilt := range []bool{false, true} {
		t.Run(map[bool]string{false: "index-behind", true: "index-rebuilt"}[rebuilt], func(t *testing.T) { mediaBecomeFileNodes(t, rebuilt) })
	}
}

// mediaBecomeFileNodes converts a format 4 graph; rebuilt: its index made
// again from the files at that start, as a new schema does.
func mediaBecomeFileNodes(t *testing.T, rebuilt bool) {
	e := newEnv(t)
	s, _ := e.open(t)
	old := oldGraph(t, s)
	s.Close()
	if rebuilt {
		if err := os.Remove(e.index); err != nil {
			t.Fatal(err)
		}
	}
	e.opts.FileDescription = func(kind, owner string) string { return kind + " de " + owner }
	s, rep := e.open(t)
	if !slices.Equal(rep.Converted, []string{"c1", "c2"}) {
		t.Fatalf("converted %v; report %+v", rep.Converted, rep)
	}
	if len(rep.Broken) != 1 || !strings.Contains(rep.Broken[0], "casse-c3.md: format 4, not converted") {
		t.Fatalf("broken %v", rep.Broken)
	}
	log := strings.Join(rep.Files, "\n")
	for _, w := range []string{"c1: media:" + oldPhoto + " becomes [[La chemise de face]]", "files/zz/" + oldOrphan + ": no node zz; copied", "file node", "c2: its property file is kept as file_old"} {
		if !strings.Contains(log, w) {
			t.Errorf("the report lacks %q:\n%s", w, log)
		}
	}

	// The old node: goal renamed, its media linked.
	c1 := mustRead(t, s, "c1")
	m := c1.Node.Meta
	if m.Format != 5 || m.Description != "La chemise, pour la retrouver." || c1.Version.Author != Convert || c1.Version.N != 2 {
		t.Fatalf("c1 %+v by %s", m, c1.Version.Author)
	}
	for _, w := range []string{"photo: \"[[La chemise de face]]\"", "![[La chemise de face]]", "[[ticket|ticket]]"} {
		if !strings.Contains(string(c1.Raw), w) {
			t.Errorf("c1 lacks %q:\n%s", w, c1.Raw)
		}
	}
	links, _ := s.Resolve("c1", []string{"La chemise de face", "ticket"})
	if len(links) != 2 {
		t.Fatalf("links %v", links)
	}

	// Its file nodes: each carries its copy.
	for _, x := range []struct {
		owner, name, title, kind string
		data                     []byte
	}{
		{"c1", oldPhoto, "La chemise de face", "image/png", oldPNG},
		{"c1", oldTicket, "ticket", "application/pdf", oldPDF},
		{"c1", oldLoose, "image · Chemise bleue", "image/png", oldPNG},
		{"c2", oldPhoto, "cover · Vieux", "image/png", oldPNG},
	} {
		id := nodefile.MediaNodeID(x.owner, x.name)
		d := mustRead(t, s, id)
		fm := d.Node.Meta
		ext := strings.TrimPrefix(filepath.Ext(x.name), ".")
		if fm.Title != x.title || fm.File != sha(x.data, ext) || fm.FileType != x.kind || fm.FileSize != int64(len(x.data)) ||
			fm.OpenedBy == nil || fm.OpenedBy.Node != x.owner || d.Version.Author != Convert {
			t.Errorf("%s/%s: %+v", x.owner, x.name, fm)
		}
		if got, err := os.ReadFile(filepath.Join(e.dir+"-files", fm.File[:2], fm.File)); err != nil || string(got) != string(x.data) {
			t.Errorf("%s/%s copy: %v", x.owner, x.name, err)
		}
		if x.owner == "c1" && (fm.Description != map[string]string{"image/png": "image", "application/pdf": "pdf"}[x.kind]+" de Chemise bleue" || fm.OpenedBy.By != "user" || fm.OpenedBy.Msg != 4) {
			t.Errorf("%s: description %q, origin %+v", id, fm.Description, fm.OpenedBy)
		}
		if x.owner == "c2" && (!fm.External || fm.TitleTrusted || fm.Archived.IsZero()) {
			t.Errorf("%s is not external and archived as its node: %+v", id, fm)
		}
	}
	if _, err := os.Stat(filepath.Join(e.dir+"-files", sha(oldJPG, "jpg")[:2], sha(oldJPG, "jpg"))); err != nil {
		t.Errorf("the orphan media is not copied: %v", err)
	}
	if d := mustRead(t, s, "c2"); !strings.Contains(string(d.Raw), "file_old: mon fichier") || d.Node.Meta.File != "" {
		t.Errorf("c2's property file is not kept aside:\n%s", d.Raw)
	}
	if _, err := s.Get(nodefile.MediaNodeID("c3", oldBad)); err == nil {
		t.Error("a file node made for a refused media")
	}
	if d := mustRead(t, s, "c3"); d.Node.Meta.Title != "Cassé" {
		t.Errorf("the unconverted node does not read: %+v", d.Node.Meta)
	}

	// Nothing left the repository: every old file on disk and in HEAD.
	ref, err := s.repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	head, err := s.repo.CommitObject(ref.Hash())
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range old {
		if got, err := os.ReadFile(filepath.Join(e.dir, filepath.FromSlash(name))); err != nil || (strings.HasPrefix(name, "files/") && string(got) != string(data)) {
			t.Errorf("%s on disk: %v", name, err)
		}
		if f, err := head.File(name); strings.HasPrefix(name, "files/") && (err != nil || f.Hash.String() != blobHash(data)) {
			t.Errorf("%s is not in HEAD as it was: %v", name, err)
		}
	}
	hash, _ := s.headHash()
	graph, _ := s.Graph()
	s.Close()

	// Started again: nothing converted, nothing made, the same HEAD.
	s, rep = e.open(t)
	if len(rep.Converted) != 0 || len(rep.Changed) != 0 || len(rep.Files) != 0 {
		t.Fatalf("again: %+v", rep)
	}
	if again, _ := s.headHash(); again != hash {
		t.Fatal("a second start committed")
	}
	s.Close()

	// A stop between the file nodes' commit and the conversion: c1 is
	// back in format 4, its file nodes there; it is converted alone.
	if err := os.WriteFile(filepath.Join(e.dir, "chemise-c1.md"), old["chemise-c1.md"], 0o600); err != nil {
		t.Fatal(err)
	}
	s, rep = e.open(t)
	defer s.Close()
	if !slices.Equal(rep.Converted, []string{"c1"}) || !strings.Contains(strings.Join(rep.Files, "\n"), "is file node") {
		t.Fatalf("resumed: %+v", rep)
	}
	after, _ := s.Graph()
	if len(after) != len(graph) {
		t.Fatalf("%d nodes, then %d", len(graph), len(after))
	}
	if d := mustRead(t, s, "c1"); d.Node.Meta.Format != 5 || !strings.Contains(string(d.Raw), "![[La chemise de face]]") {
		t.Fatalf("c1 not converted again:\n%s", d.Raw)
	}
}
