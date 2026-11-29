// Package passage cuts a node's content into passages, the pieces search
// finds and node_read reads, each at its anchor (#827):
//
//	a page's Markdown   a section       #Heading (#Parent#Heading for a name met twice)
//	a PDF               a page          #page=7
//	a text file         a block of lines #l=120
//
// The text of a page before its first heading is the passage at "#". An
// anchor is a link too: [[Title#Heading]], [[Title#page=7]].
//
// Markdown is the page's; an Extractor reads a file's bytes (PDF, text),
// for the file a node may carry. Anchors are matched as links are, by
// nodefile.LinkKey: case, diacritics and spaces aside.
package passage

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
)

// Passage is a piece of a node's content.
type Passage struct {
	// Anchor is where it is: "#Heading", "#page=7", "#l=120", or "#" for
	// a page's text before its first heading.
	Anchor string `json:"anchor"`
	// Label names it in an outline: the heading as written, "page 7",
	// "lines 120-199"; "" for the text before the first heading.
	Label string `json:"label,omitempty"`
	// Level is a heading's (1-6): reading a section reads the sections
	// under it too. 0 for a passage that is no section.
	Level int `json:"level,omitempty"`
	// Line is its first line in its text, for a section or a block of
	// lines (an anchor #l=N reads the passage that holds line N); 0 for
	// a PDF's page.
	Line int `json:"line,omitempty"`
	// Path is a section's headings above it, outermost first.
	Path []string `json:"-"`
	Text string   `json:"-"`
}

// Heading tells a passage that is a section under a heading: its label
// is someone's words, searched as a heading.
func (p Passage) Heading() bool { return p.Level > 0 }

// Top is the anchor of a page's text before its first heading.
const Top = "#"

// Extractor cuts a file's bytes into passages.
type Extractor interface {
	Passages(r io.ReaderAt, size int64) ([]Passage, error)
}

// ForFile is the extractor of a file of that media type, or of that
// name's extension when its type says nothing; nil when its content is
// not read (an image, a video).
func ForFile(mediaType, name string) Extractor {
	mt := strings.ToLower(strings.TrimSpace(strings.SplitN(mediaType, ";", 2)[0]))
	ext := strings.ToLower(name)
	if i := strings.LastIndex(ext, "."); i >= 0 {
		ext = ext[i:]
	} else {
		ext = ""
	}
	switch {
	case mt == "application/pdf" || ext == ".pdf":
		return PDF
	case mt == "text/markdown" || ext == ".md" || ext == ".markdown":
		return markdownFile{}
	case strings.HasPrefix(mt, "text/") || mt == "application/json" || mt == "application/xml":
		return Lines
	case mt == "" || mt == "application/octet-stream":
		switch ext {
		case ".txt", ".csv", ".tsv", ".json", ".xml", ".yaml", ".yml", ".log", ".srt", ".vtt", ".html", ".htm":
			return Lines
		}
	}
	return nil
}

// markdownFile reads a Markdown file as a page: a section each.
type markdownFile struct{}

func (markdownFile) Passages(r io.ReaderAt, size int64) ([]Passage, error) {
	text, err := readText(r, size)
	if err != nil {
		return nil, err
	}
	return Markdown(text), nil
}

// readText reads a text file, at most textMax bytes, as valid UTF-8.
func readText(r io.ReaderAt, size int64) (string, error) {
	raw, err := io.ReadAll(io.NewSectionReader(r, 0, min(size, textMax)))
	if err != nil {
		return "", err
	}
	return strings.ToValidUTF8(string(raw), ""), nil
}

// textMax is the most bytes of a file whose text is read.
const textMax = 8 << 20

// Normalize is an anchor as written in a link or given to node_read: with
// its leading #, its spaces trimmed; "" stays "".
func Normalize(at string) string {
	at = strings.TrimSpace(at)
	if at == "" {
		return ""
	}
	if !strings.HasPrefix(at, "#") {
		at = "#" + at
	}
	return at
}

// lineAnchor is the line an anchor #l=N names; 0 when it names none.
func lineAnchor(at string) int {
	s, ok := strings.CutPrefix(at, "#l=")
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 1 {
		return 0
	}
	return n
}

// PageAnchor is a PDF's page as an anchor.
func PageAnchor(n int) string { return fmt.Sprintf("#page=%d", n) }

// LineAnchor is a line as an anchor.
func LineAnchor(n int) string { return fmt.Sprintf("#l=%d", n) }

// At is the text at an anchor of passages, and the anchor it was found
// at (the passage's own): a section with the sections under it; the
// passage of a page; for #l=N, the passage that holds line N. A heading
// matches as a link does (nodefile.LinkKey); #Parent#Heading names one
// under its parent. ok is false when no passage is at the anchor.
func At(ps []Passage, at string) (text, anchor, label string, ok bool) {
	at = Normalize(at)
	if at == "" {
		return "", "", "", false
	}
	i := find(ps, at)
	if i < 0 {
		return "", "", "", false
	}
	p := ps[i]
	text = p.Text
	if p.Level > 0 {
		for _, q := range ps[i+1:] {
			if q.Level == 0 || q.Level <= p.Level {
				break
			}
			text += q.Text
		}
	}
	return text, p.Anchor, p.Label, true
}

// find is the index of the passage at an anchor, or -1: its own anchor
// first, then the line #l=N names, then a heading by its path.
func find(ps []Passage, at string) int {
	key := nodefile.LinkKey(at)
	for i, p := range ps {
		if nodefile.LinkKey(p.Anchor) == key {
			return i
		}
	}
	if n := lineAnchor(at); n > 0 {
		best := -1
		for i, p := range ps {
			if p.Line > 0 && p.Line <= n && (best < 0 || p.Line >= ps[best].Line) {
				best = i
			}
		}
		return best
	}
	// #Heading names the first section of that name, wherever it is;
	// #A#B the first B under an A.
	var want []string
	for s := range strings.SplitSeq(strings.TrimPrefix(at, "#"), "#") {
		if k := nodefile.LinkKey(s); k != "" {
			want = append(want, k)
		}
	}
	if len(want) == 0 {
		return -1
	}
	for i, p := range ps {
		if p.Level == 0 {
			continue
		}
		if nodefile.LinkKey(p.Label) != want[len(want)-1] {
			continue
		}
		// The headings above it need only appear in order, as in Obsidian.
		j := len(want) - 2
		for k := len(p.Path) - 1; j >= 0 && k >= 0; k-- {
			if nodefile.LinkKey(p.Path[k]) == want[j] {
				j--
			}
		}
		if j < 0 {
			return i
		}
	}
	return -1
}

// Entry is a passage in an outline: where it is, what it is, how long.
type Entry struct {
	Anchor string `json:"anchor"`
	Label  string `json:"label,omitempty"`
	Level  int    `json:"level,omitempty"`
	Chars  int    `json:"chars"`
}

// Outline is the passages as an outline, without their text.
func Outline(ps []Passage) []Entry {
	out := make([]Entry, 0, len(ps))
	for _, p := range ps {
		out = append(out, Entry{Anchor: p.Anchor, Label: p.Label, Level: p.Level, Chars: len([]rune(p.Text))})
	}
	return out
}
