package passage

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

const page = `Une ligne avant tout titre.

## Section 1
Le premier.

## Section 2
Le mot girafe est ici.

` + "```" + `
## pas un titre
` + "```" + `

### Détail
Sous la section 2.

## Section 3
La fin.

### Détail
Un autre détail.
`

func TestMarkdownSections(t *testing.T) {
	ps := Markdown(page)
	var anchors []string
	for _, p := range ps {
		anchors = append(anchors, p.Anchor)
	}
	want := []string{"#", "#Section 1", "#Section 2", "#Détail", "#Section 3", "#Section 3#Détail"}
	if strings.Join(anchors, "|") != strings.Join(want, "|") {
		t.Fatalf("anchors = %q, want %q", anchors, want)
	}
	if ps[0].Text != "Une ligne avant tout titre.\n\n" || ps[0].Label != "" || ps[0].Level != 0 {
		t.Errorf("top = %+v", ps[0])
	}
	if !strings.Contains(ps[2].Text, "girafe") || !strings.Contains(ps[2].Text, "## pas un titre") || strings.Contains(ps[2].Text, "Sous la") {
		t.Errorf("section 2 = %q: a heading in fenced code cuts nothing, the next heading does", ps[2].Text)
	}
	var all strings.Builder
	for _, p := range ps {
		all.WriteString(p.Text)
	}
	if all.String() != page {
		t.Errorf("the passages do not make the page again:\n%s", all.String())
	}
}

// Two headings of a name that no heading above tells apart: the second is
// at its line, and read there.
func TestMarkdownSameHeadings(t *testing.T) {
	ps := Markdown("## Notes\nun\n\n## Notes\ndeux\n")
	if len(ps) != 2 || ps[0].Anchor != "#Notes" || ps[1].Anchor != "#l=4" {
		t.Fatalf("anchors = %+v", Outline(ps))
	}
	if text, _, _, ok := At(ps, ps[1].Anchor); !ok || text != "## Notes\ndeux\n" {
		t.Errorf("At(#l=4) = %q", text)
	}
}

func TestAt(t *testing.T) {
	ps := Markdown(page)
	for _, c := range []struct {
		at, anchor, has, hasnt string
	}{
		{"#Section 2", "#Section 2", "Sous la section 2", "La fin"}, // its subsections too
		{"section 2", "#Section 2", "girafe", "Le premier"},         // # and case optional
		{"#Detail", "#Détail", "Sous la section 2", "Un autre"},     // diacritics aside; the first
		{"#Section 3#Détail", "#Section 3#Détail", "Un autre", "Sous la"},
		{"#Section 1#Section 3", "", "", ""}, // no Section 3 under Section 1
		{"#", "#", "avant tout titre", "Section 1"},
		{"#l=7", "#Section 2", "girafe", ""}, // the section that holds line 7
		{"#Nope", "", "", ""},
	} {
		text, anchor, _, ok := At(ps, c.at)
		if anchor != c.anchor || ok != (c.anchor != "") {
			t.Errorf("At(%q) = %q, %v; want %q", c.at, anchor, ok, c.anchor)
			continue
		}
		if !strings.Contains(text, c.has) || c.hasnt != "" && strings.Contains(text, c.hasnt) {
			t.Errorf("At(%q) = %q: want %q, not %q", c.at, text, c.has, c.hasnt)
		}
	}
	if o := Outline(ps); len(o) != len(ps) || o[2].Anchor != "#Section 2" || o[2].Level != 2 || o[2].Chars == 0 {
		t.Errorf("outline = %+v", o)
	}
}

func TestLines(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 200; i++ {
		fmt.Fprintf(&b, "ligne %d\n", i)
	}
	ps, err := Lines.Passages(strings.NewReader(b.String()), int64(b.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 3 || ps[1].Anchor != "#l=81" || ps[1].Label != "lines 81-160" || !strings.HasPrefix(ps[1].Text, "ligne 81\n") {
		t.Fatalf("blocks = %+v", Outline(ps))
	}
	text, anchor, _, ok := At(ps, "#l=120")
	if !ok || anchor != "#l=81" || !strings.Contains(text, "ligne 120\n") || strings.Contains(text, "ligne 161\n") {
		t.Errorf("At(#l=120) = %q, %v", anchor, ok)
	}
}

// pdfPagesDoc builds a PDF of pages, each showing its text, with a
// correct xref table.
func pdfPagesDoc(texts []string) []byte {
	n := len(texts)
	// 1 catalog, 2 pages, 3 font, then a page and its content each.
	objs := []string{"<< /Type /Catalog /Pages 2 0 R >>", "", "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"}
	var kids []string
	for i, t := range texts {
		pageObj, contentObj := 4+2*i, 5+2*i
		kids = append(kids, fmt.Sprintf("%d 0 R", pageObj))
		stream := fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET", t)
		objs = append(objs,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents %d 0 R /Resources << /Font << /F1 3 0 R >> >> >>", contentObj),
			fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
	}
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n)
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return b.Bytes()
}

func TestPDFPages(t *testing.T) {
	var texts []string
	for i := 1; i <= 10; i++ {
		texts = append(texts, fmt.Sprintf("Contenu de la page %d", i))
	}
	texts[6] = "Le mot ornithorynque est page 7"
	doc := pdfPagesDoc(texts)
	ex := ForFile("application/pdf", "")
	if ex == nil {
		t.Fatal("no extractor for a PDF")
	}
	ps, err := ex.Passages(bytes.NewReader(doc), int64(len(doc)))
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 10 {
		t.Fatalf("%d pages, want 10: %+v", len(ps), Outline(ps))
	}
	for i, p := range ps {
		if p.Anchor != fmt.Sprintf("#page=%d", i+1) || p.Label != fmt.Sprintf("page %d", i+1) || p.Heading() {
			t.Errorf("page %d = %+v", i+1, p)
		}
	}
	text, anchor, _, ok := At(ps, "#page=7")
	if !ok || anchor != "#page=7" || !strings.Contains(text, "ornithorynque") || strings.Contains(text, "page 6") || strings.Contains(text, "page 8") {
		t.Errorf("At(#page=7) = %q %q %v: that page's text only", text, anchor, ok)
	}
	if _, _, _, ok := At(ps, "#page=11"); ok {
		t.Error("a page past the last is no passage")
	}
}

func TestPDFMalformed(t *testing.T) {
	bad := []byte("%PDF-1.4\nnot really")
	if _, err := PDF.Passages(bytes.NewReader(bad), int64(len(bad))); err == nil {
		t.Error("a broken PDF is an error")
	}
}

func TestForFile(t *testing.T) {
	for _, c := range []struct {
		mt, name string
		want     Extractor
	}{
		{"application/pdf", "x", PDF},
		{"", "Facture.PDF", PDF},
		{"text/plain; charset=utf-8", "", Lines},
		{"", "notes.txt", Lines},
		{"text/markdown", "", markdownFile{}},
		{"image/png", "a.png", nil},
		{"video/mp4", "a.mp4", nil},
		{"", "a.bin", nil},
	} {
		if got := ForFile(c.mt, c.name); got != c.want {
			t.Errorf("ForFile(%q, %q) = %T, want %T", c.mt, c.name, got, c.want)
		}
	}
	md := "# A\nun\n# B\ndeux\n"
	ps, err := ForFile("", "x.md").Passages(strings.NewReader(md), int64(len(md)))
	if err != nil || len(ps) != 2 || ps[1].Anchor != "#B" {
		t.Errorf("markdown file = %+v, %v", ps, err)
	}
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{"": "", " Titre ": "#Titre", "#page=3": "#page=3", "#": "#"} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}
