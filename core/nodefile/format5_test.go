package nodefile

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"
)

const (
	medPhoto  = "med_0123456789abcdef0123456789abcdef.png"
	medTicket = "med_11111111111111111111111111111111.pdf"
	medLabel  = "med_22222222222222222222222222222222.jpg"
	medShot   = "med_33333333333333333333333333333333.webp"
	medLoose  = "med_66666666666666666666666666666666.png"
)

// A node of format 4 (testdata/format4.md) names its media in properties
// (a value, a list) and in its page (an image, a link, bare words); each
// gets a file node's id and a title, unique in the node, the same at
// every call; a media found only in its folder comes after them.
func TestOldMediaOf(t *testing.T) {
	raw, err := os.ReadFile("testdata/format4.md")
	if err != nil {
		t.Fatal(err)
	}
	got, err := OldMediaOf(raw, []string{medLoose, medPhoto, "notes.txt"})
	if err != nil {
		t.Fatal(err)
	}
	want := []OldMedia{
		{Name: medPhoto, Title: "photo · Chemise bleue", Kind: "image", Named: true},
		{Name: medTicket, Title: "ticket de caisse", Kind: "pdf", Named: true},
		{Name: medLabel, Title: "Étiquette de la chemise", Kind: "image", Named: true},
		{Name: medShot, Title: "image · Chemise bleue", Kind: "image", Named: true},
		{Name: medLoose, Title: "image · Chemise bleue 2", Kind: "image"},
	}
	if len(got) != len(want) {
		t.Fatalf("%d media: %+v", len(got), got)
	}
	for i, w := range want {
		w.ID = MediaNodeID("c4em1se", w.Name)
		if got[i] != w {
			t.Errorf("media %d: %+v, want %+v", i, got[i], w)
		}
		if !IDOK(got[i].ID) {
			t.Errorf("id %q", got[i].ID)
		}
	}
	again, _ := OldMediaOf(raw, []string{medPhoto, medLoose})
	if len(again) != len(got) || again[4] != got[4] {
		t.Error("another call gives other ids or titles")
	}
	if MediaNodeID("other", medPhoto) == got[0].ID {
		t.Error("another node's media has the same id")
	}
}

// Format 4 → 5 reads the old file: goal becomes description, a property
// named as a field of format 5 is kept under another name, every media
// becomes a link to its file node (in a property, an image, a link, bare
// words), the code untouched; what it gives reads, and converting it again
// changes nothing.
func TestFormat4ToFile(t *testing.T) {
	raw, err := os.ReadFile("testdata/format4.md")
	if err != nil {
		t.Fatal(err)
	}
	out, err := Upgrade(raw, Conversions())
	if err != nil {
		t.Fatal(err)
	}
	n, err := Parse(out)
	if err != nil {
		t.Fatal(err)
	}
	m := n.Meta
	if m.Format != 5 || m.Description != "La chemise bleue, pour la retrouver." || m.File != "" {
		t.Fatalf("format %d, description %q, file %q:\n%s", m.Format, m.Description, m.File, out)
	}
	props := map[string]any{}
	for _, p := range m.Props() {
		props[p.Key] = p.Any()
	}
	if props["photo"] != "[[photo · Chemise bleue]]" || props["Description_old"] != "une note de l'utilisateur" || props["Description"] != nil {
		t.Errorf("props %v", props)
	}
	if l, _ := props["scans"].([]any); len(l) != 2 || l[0] != "[[ticket de caisse]]" || l[1] != "[[photo · Chemise bleue]]" {
		t.Errorf("scans %v", props["scans"])
	}
	body := n.Text()
	for _, w := range []string{
		"\n![[Étiquette de la chemise]]\n",
		"Le [[ticket de caisse|ticket de caisse]] est gardé.",
		"Une capture : [[image · Chemise bleue]]",
		"`media:med_44444444444444444444444444444444.png`",
		"![x](media:med_55555555555555555555555555555555.png)",
	} {
		if !strings.Contains(body, w) {
			t.Errorf("the page lacks %q:\n%s", w, body)
		}
	}
	if strings.Count(body, "media:") != 2 {
		t.Errorf("a media left outside the code:\n%s", body)
	}
	if again, err := Upgrade(out, Conversions()); err != nil || !bytes.Equal(again, out) {
		t.Errorf("converted again: %v", err)
	}
	// The format-4 version, read again, gives the same bytes: a version of
	// the history converted in memory links the same nodes.
	if twice, _ := Upgrade(raw, Conversions()); !bytes.Equal(twice, out) {
		t.Error("the same file converts to other bytes")
	}
}

// A file without goal, media nor a taken name keeps its bytes but its
// format line.
func TestFormat4KeepsBytes(t *testing.T) {
	old := "---\nformat: 4\nid: n1\n# a comment\ntitle: Plan\ncreated: 2026-11-20T09:00:00Z\n---\nLe plan.\n"
	out, err := Upgrade([]byte(old), Conversions())
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(old, "format: 4", "format: 5", 1); string(out) != want {
		t.Errorf("converted:\n%s\nwant:\n%s", out, want)
	}
}

const fileName64 = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"

// A node that carries a file round-trips; a file's name that is not one,
// or its type without it, does not read; an author never writes it.
func TestFileField(t *testing.T) {
	raw := "---\nformat: 5\nid: f1\ntitle: Ticket\ndescription: Le ticket de caisse.\nfile: " + fileName64 + ".pdf\nfile_type: application/pdf\nfile_size: 2048\ncreated: 2026-11-20T09:00:00Z\n---\n"
	n, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if n.Meta.File != fileName64+".pdf" || n.Meta.FileType != "application/pdf" || n.Meta.FileSize != 2048 {
		t.Fatalf("%+v", n.Meta)
	}
	if out := mustBytes(t, n); string(out) != raw {
		t.Errorf("written:\n%s", out)
	}
	n.Meta.Title = "Ticket de caisse"
	again, err := Parse(mustBytes(t, n))
	if err != nil || again.Meta.File != n.Meta.File || again.Meta.FileSize != 2048 {
		t.Fatalf("written again: %v %+v", err, again)
	}
	if b, _ := n.AuthorBytes(); bytes.Contains(b, []byte("file")) {
		t.Errorf("an author's bytes hold the file:\n%s", b)
	}
	for _, bad := range []string{
		strings.Replace(raw, fileName64+".pdf", "../secret.pdf", 1),
		strings.Replace(raw, fileName64+".pdf", fileName64+".svg", 1),
		strings.Replace(raw, "file: "+fileName64+".pdf\n", "", 1),
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("read:\n%s", bad)
		}
	}
	m := Meta{ID: "f2", Title: "x", Created: time.Now()}
	for _, k := range []string{"file", "File", "file_type", "file_size", "description"} {
		if err := m.SetProp(k, "x"); err == nil {
			t.Errorf("%s set as a property", k)
		}
	}
	if FileType(fileName64+".mp4") != "video/mp4" || FileType("x.mp4") != "" || FileKind("application/pdf") != "pdf" {
		t.Error("file types")
	}
}
