package main

import (
	"fmt"
	"strings"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
	"github.com/Alexis-Marcel/eriphe-system/core/passage"
)

// Reading a node by its passages (#827): node_find gives where the words
// are (an anchor: #Heading, #page=7, #l=120), node_read reads there
// (at), and the page's [[links]], with their anchors ([[Plan#Budget]]),
// say which node to read next and where. A short page is read whole, as
// it always was; a long one, without at, gives its outline, each passage
// with its anchor and its length, so that a 40-page PDF or a long note is
// read where it matters, not all at once.

const (
	// nodeWholeMax is the most runes of a page node_read gives whole
	// without at; a longer one gives its outline.
	nodeWholeMax = 12000
	// readAll is the at that reads the whole page however long, before
	// a node_write that replaces it.
	readAll = "all"
	// nodeRefsMost is the most links node_read resolves for the text it
	// gives.
	nodeRefsMost = 50
)

// nodePassages are a node's passages: its page's sections, then those of
// the file it carries (a PDF's pages: nodestore's FilePassages), as the
// index has them.
func (c *core) nodePassages(d *nodestore.Doc, body string) []passage.Passage {
	return append(passage.Markdown(body), c.nodes.FilePassages(d.Node.Meta)...)
}

// readContent writes in out what node_read gives of a node's content at
// at: the whole page (body) when it is short or at is "all"; its outline
// when it is long and at is ""; else the passage at that anchor
// (passage), which is a part of the page, never a body to write back. A
// node that carries a file with passages (a PDF) gives its outline with
// its short page: the file is read where it matters.
// The [[links]] of the text given are resolved (refs).
func (c *core) readContent(out map[string]any, d *nodestore.Doc, at string) error {
	id := d.Node.Meta.ID
	body := nodeBody(d.Raw)
	at = strings.TrimSpace(at)
	text := body
	filePassages := len(c.nodes.FilePassages(d.Node.Meta)) > 0
	switch {
	case at == "" && filePassages && runeLen(body) <= nodeWholeMax:
		out["body"] = body
		out["outline"] = passage.Outline(c.nodePassages(d, body))
		out["note"] = "The node carries a file: its outline, each part at its anchor (#page=7). Read a part with at."
	case strings.EqualFold(at, readAll), at == "" && runeLen(body) <= nodeWholeMax:
		out["body"] = body
	case at == "":
		out["outline"] = passage.Outline(c.nodePassages(d, body))
		out["chars"] = runeLen(body)
		out["note"] = fmt.Sprintf("A long page (%d characters): its outline, each part at its anchor. Read a part with at (an anchor), or the whole page with at %q before a node_write.", runeLen(body), readAll)
		return nil
	default:
		var anchor, label string
		var ok bool
		text, anchor, label, ok = passage.At(c.nodePassages(d, body), at)
		if !ok {
			return fmt.Errorf("node %s has no part at %s: node_read without at gives its outline", id, passage.Normalize(at))
		}
		out["passage"] = text
		out["at"] = anchor
		if label != "" {
			out["label"] = label
		}
		out["note"] = fmt.Sprintf("A part of the page: node_edit changes it; node_write replaces the whole page (read it with at %q first).", readAll)
	}
	if refs := c.textRefs(id, text); len(refs) > 0 {
		out["refs"] = refs
	}
	return nil
}

// textRef is a [[link]] of a text node_read gives, resolved: node_read
// reads it, at its anchor when it names one.
type textRef struct {
	Name string `json:"name"`         // as the text writes it
	ID   string `json:"id"`           // the node it opens
	At   string `json:"at,omitempty"` // the anchor of a passage in it
}

// textRefs are the [[links]] of a node's text that open a node, each
// with its anchor, at most nodeRefsMost.
func (c *core) textRefs(id, text string) []textRef {
	var names []string
	seen := map[string]bool{}
	for _, l := range nodefile.WikiLinks(text) {
		if k := nodefile.LinkKey(l.Name); !seen[k] && len(names) < nodeRefsMost {
			seen[k] = true
			names = append(names, l.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	found, err := c.nodes.Resolve(id, names)
	if err != nil {
		return nil
	}
	var out []textRef
	for _, name := range names {
		x, ok := found[name]
		if !ok {
			continue
		}
		r := textRef{Name: name, ID: x.ID}
		if nodefile.LinkKey(x.Title) != nodefile.LinkKey(name) { // a title with a # of its own is no anchor
			if _, anchor := nodefile.SplitAnchor(name); anchor != "" {
				r.At = anchor
			}
		}
		out = append(out, r)
	}
	return out
}
