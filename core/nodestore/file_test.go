package nodestore

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
)

// A node that carries a file: made with it, its file replaced in a new
// version (the old one still named by the version before, both kept),
// never changed by a write; a node that carries none says so.
func TestNodeCarriesFile(t *testing.T) {
	e := newEnv(t)
	s, _ := e.open(t)
	defer s.Close()
	one, two := []byte("\x89PNG\r\n\x1a\nun"), []byte("\x89PNG\r\n\x1a\ndeux")
	d, err := s.CreateFile(New{Title: "Photo", Description: "Une photo.", Author: "brain"}, bytes.NewReader(one), "png")
	if err != nil {
		t.Fatal(err)
	}
	id, first := d.Node.Meta.ID, d.Node.Meta.File
	if first != sha(one, "png") || d.Node.Meta.FileType != "image/png" || d.Node.Meta.FileSize != int64(len(one)) {
		t.Fatalf("made %+v", d.Node.Meta)
	}
	d2, err := s.SetFile(id, d.Version.Hash, "brain", bytes.NewReader(two), "png", false)
	if err != nil {
		t.Fatal(err)
	}
	if d2.Node.Meta.File != sha(two, "png") || d2.Version.N != 2 {
		t.Fatalf("replaced %+v v%d", d2.Node.Meta, d2.Version.N)
	}
	if v1 := mustReadAt(t, s, id, 1); v1.Node.Meta.File != first {
		t.Errorf("version 1 names %q", v1.Node.Meta.File)
	}
	for _, name := range []string{first, d2.Node.Meta.File} {
		if f, _, err := s.OpenBytes(name); err != nil {
			t.Errorf("%s: %v", name, err)
		} else {
			f.Close()
		}
	}
	f, m, err := s.NodeFile(id)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(f)
	f.Close()
	if !bytes.Equal(got, two) || m.File != d2.Node.Meta.File {
		t.Errorf("its file %q", got)
	}
	if _, err := s.Change(id, d2.Version.Hash, "brain", func(n *nodefile.Node) error { n.Meta.File = first; return nil }); err == nil {
		t.Error("a write changed the node's file")
	}
	plain := mustCreate(t, s, New{Title: "Sans", Body: "x"})
	if _, _, err := s.NodeFile(plain.Node.Meta.ID); !errors.Is(err, ErrNoFile) {
		t.Errorf("a node without a file: %v", err)
	}
}

// The index knows a node that carries a file by its media type, kept
// after a rebuild from the files; the last changed nodes leave those out
// unless asked.
func TestIndexKnowsFileNodes(t *testing.T) {
	e := newEnv(t)
	s, _ := e.open(t)
	note := mustCreate(t, s, New{Title: "Note", Body: "x"})
	d, err := s.CreateFile(New{Title: "Facture", Author: "brain"}, bytes.NewReader([]byte("%PDF-1.4\n")), "pdf")
	if err != nil {
		t.Fatal(err)
	}
	id := d.Node.Meta.ID
	check := func(s *Store) {
		t.Helper()
		if x, _ := s.Get(id); x.FileType != "application/pdf" {
			t.Errorf("file node's type %q", x.FileType)
		}
		if x, _ := s.Get(note.Node.Meta.ID); x.FileType != "" {
			t.Errorf("note's type %q", x.FileType)
		}
		if got, _ := s.Recent(false, false, 0); len(got) != 1 || got[0].ID != note.Node.Meta.ID {
			t.Errorf("recent, notes only: %+v", got)
		}
		if got, _ := s.Recent(false, true, 0); len(got) != 2 {
			t.Errorf("recent, files too: %+v", got)
		}
	}
	check(s)
	s.Close()
	setSchema(t, e.index, schemaVersion-1)
	s, _ = e.open(t)
	defer s.Close()
	check(s)
}

// A file written by hand naming bytes the nodes' files do not hold: the
// store opens, the node reads, its file is reported missing.
func TestNodeFileMissing(t *testing.T) {
	e := newEnv(t)
	s, _ := e.open(t)
	s.Close()
	name := strings.Repeat("ab", 32) + ".pdf"
	raw := "---\nformat: 5\nid: h1\ntitle: À la main\nfile: " + name + "\nfile_type: application/pdf\nfile_size: 12\ncreated: 2026-11-20T09:00:00Z\n---\nÉcrit à la main.\n"
	if err := os.WriteFile(filepath.Join(e.dir, "main-h1.md"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	s, rep := e.open(t)
	defer s.Close()
	if len(rep.Broken) != 0 {
		t.Fatalf("broken %v", rep.Broken)
	}
	if d := mustRead(t, s, "h1"); d.Node.Meta.File != name {
		t.Fatalf("read %+v", d.Node.Meta)
	}
	if _, _, err := s.NodeFile("h1"); !errors.Is(err, ErrFileMissing) {
		t.Errorf("missing file: %v", err)
	}
	if ps := s.FilePassages(mustRead(t, s, "h1").Node.Meta); len(ps) != 0 {
		t.Errorf("passages of a missing file: %v", ps)
	}
}

func mustReadAt(t *testing.T, s *Store, id string, n int) *Doc {
	t.Helper()
	d, err := s.Read(id, n)
	if err != nil {
		t.Fatal(err)
	}
	return d
}
