package passage

import (
	"strings"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
)

// Markdown cuts a page into its sections: one per heading of the page
// (not a callout's, never a line of fenced code), from its heading to the
// next one, whatever its level; the text before the first heading, if
// any, is the passage at "#". A section's anchor is #Heading; a heading
// met again is #Parent#Heading, its nearest heading above that tells it
// apart (Obsidian's way), or #l=N, its line, when none does: each passage
// has its own.
func Markdown(body string) []Passage {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	lines := strings.SplitAfter(body, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	type head struct {
		line, level int
		text        string
	}
	var heads []head
	for _, b := range nodefile.ReadPage(body).Blocks {
		if b.Kind == nodefile.KindHeading && b.Line >= 1 && b.Line <= len(lines) {
			heads = append(heads, head{b.Line, b.Level, strings.TrimSpace(b.Text)})
		}
	}
	text := func(from, to int) string { return strings.Join(lines[from-1:to-1], "") } // lines from..to-1
	var out []Passage
	first := len(lines) + 1
	if len(heads) > 0 {
		first = heads[0].line
	}
	if t := text(1, first); strings.TrimSpace(t) != "" {
		out = append(out, Passage{Anchor: Top, Line: 1, Text: t})
	}
	seen := map[string]int{} // anchors given, by key
	var stack []head         // the headings above, outermost first
	for i, h := range heads {
		for len(stack) > 0 && stack[len(stack)-1].level >= h.level {
			stack = stack[:len(stack)-1]
		}
		path := make([]string, 0, len(stack))
		for _, s := range stack {
			path = append(path, s.text)
		}
		end := len(lines) + 1
		if i+1 < len(heads) {
			end = heads[i+1].line
		}
		anchor := "#" + h.text
		for k := len(path) - 1; seen[nodefile.LinkKey(anchor)] > 0 && k >= 0; k-- {
			anchor = "#" + path[k] + anchor // the nearest heading above that tells it apart
		}
		if seen[nodefile.LinkKey(anchor)] > 0 {
			anchor = LineAnchor(h.line) // none does: its line
		}
		seen[nodefile.LinkKey(anchor)]++
		out = append(out, Passage{Anchor: anchor, Label: h.text, Level: h.level, Line: h.line, Path: path, Text: text(h.line, end)})
		stack = append(stack, h)
	}
	return out
}
