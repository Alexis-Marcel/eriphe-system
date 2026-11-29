package main

import (
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// A file the user attached to a message can be kept with a node (#748):
// the photo of a shirt in the node of that shirt, a recipe's PDF in the
// recipe's. The brain gives node_set a property whose value is the
// attachment's id (photo: att_…): code makes a file node that carries the
// file (nodestore.CreateFile: its bytes in the nodes' files), titled from
// the attachment's name, and the property links it, [[title]]. The page
// shows that property as the node's picture (pageProps). The bytes never
// go through a model.
//
// What code keeps:
//   - only an attachment of one of the user's messages, found by its id,
//     never a path the brain names;
//   - an image (PNG, JPEG, GIF, WebP) or a PDF, sniffed from its bytes; a
//     text is written in the node's body instead (the attachments as
//     file nodes of every type come with #830);
//   - all is checked before anything is kept: refused, nothing is;
//   - an attachment from a channel the user did not trust taints the
//     turn, as reading it does (readAttachment): the file node is
//     external, its title (the attachment's name) not trusted.

// attachTypes are the types an attachment kept with a node may be, sniffed
// from its bytes, with the extension each is stored under.
var attachTypes = map[string]string{"image/png": "png", "image/jpeg": "jpg", "image/gif": "gif", "image/webp": "webp", "application/pdf": "pdf"}

// nodeAttach makes a file node for each attachment props name (a value
// att_…, or a list of them), and gives props with a link to it, [[title]],
// in its place, and those links, property by property. Props without an
// attachment are given as they are.
func (c *core) nodeAttach(id string, meta nodefile.Meta, props map[string]any) (map[string]any, map[string]any, error) {
	type kept struct {
		att  *Attachment
		ext  string
		kind string
	}
	files := map[string]kept{}
	var order, keys []string
	look := func(k string, v any) error {
		s, ok := v.(string)
		if !ok || !attachmentID.MatchString(strings.TrimSpace(s)) {
			return nil
		}
		s = strings.TrimSpace(s)
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
		if _, ok := files[s]; ok {
			return nil
		}
		a, err := c.store.attachment(s)
		if err != nil {
			return fmt.Errorf("%s: no such attachment (its id is in a [pièce jointe …] line of the user's message)", s)
		}
		head, err := readHead(c.store.attachmentPath(a.ID))
		if err != nil {
			return fmt.Errorf("%s: the attachment's file is gone", s)
		}
		kind := http.DetectContentType(head)
		ext, ok := attachTypes[kind]
		if !ok {
			return fmt.Errorf("%s (%q, %s): a node keeps an image or a PDF only; write a text in its body", s, a.Name, a.Type)
		}
		files[s] = kept{att: a, ext: ext, kind: kind}
		order = append(order, s)
		return nil
	}
	for _, k := range slices.Sorted(maps.Keys(props)) {
		vals, isList := props[k].([]any)
		if !isList {
			vals = []any{props[k]}
		}
		for _, v := range vals {
			if err := look(k, v); err != nil {
				return nil, nil, err
			}
		}
	}
	if len(files) == 0 {
		return props, nil, nil
	}
	// The properties checked as they will be written, before any file is
	// kept: a name refused keeps nothing.
	probe := meta
	probe.Extra = slices.Clone(meta.Extra)
	for _, k := range slices.Sorted(maps.Keys(props)) {
		if err := probe.SetProp(k, swapAttachments(props[k], func(string) string { return "[[file]]" })); err != nil {
			return nil, nil, err
		}
	}
	tainted := false
	for _, s := range order {
		if c.fromUntrusted(files[s].att.Seq) {
			c.turn.taint(c.store.msgTaint(files[s].att.Seq)) // as reading it would
			tainted = true
		}
	}
	lang := c.userLang()
	links := map[string]string{}
	for _, s := range order {
		f := files[s]
		title := attachTitle(f.att.Name, meta.Title, f.ext)
		title = c.nodes.FreeTitle(title)
		desc := fmt.Sprintf(tr(lang, "file.description.image"), meta.Title)
		if f.ext == "pdf" {
			desc = fmt.Sprintf(tr(lang, "file.description.pdf"), meta.Title)
		}
		origin := c.turnOrigin()
		origin.Node = id
		r, err := os.Open(c.store.attachmentPath(f.att.ID))
		if err != nil {
			return nil, nil, fmt.Errorf("%s: the attachment's file is gone", s)
		}
		d, err := c.nodes.CreateFile(nodestore.New{Title: title, Description: desc, External: tainted || meta.External,
			TitleTrusted: !tainted && !(meta.External && !meta.TitleTrusted), OpenedBy: origin, Author: byBrain}, r, f.ext)
		r.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("%s (%q): %w", s, f.att.Name, err)
		}
		links[s] = "[[" + d.Node.Meta.Title + "]]"
		log.Printf("node %s: attachment %s (%s) kept as file node %s « %s »", id, s, humanSize(d.Node.Meta.FileSize), d.Node.Meta.ID, d.Node.Meta.Title)
	}
	out, linked := maps.Clone(props), map[string]any{}
	for _, k := range keys {
		out[k] = swapAttachments(props[k], func(s string) string { return links[s] })
		linked[k] = out[k]
	}
	return out, linked, nil
}

// attachTitle is a file node's title from its attachment's name (its
// extension left out), or what it is and its node's title: words a
// [[link]] can name.
func attachTitle(name, node, ext string) string {
	base := strings.TrimSuffix(filepath.Base(strings.TrimSpace(name)), filepath.Ext(name))
	base = strings.Map(func(r rune) rune {
		if strings.ContainsRune("[]|#^\\\r\n\t", r) {
			return ' '
		}
		return r
	}, base)
	base = strings.Join(strings.Fields(base), " ")
	if base == "" || base == "." {
		kind := "photo"
		if ext == "pdf" {
			kind = "document"
		}
		base = kind + " · " + strings.Join(strings.Fields(node), " ")
	}
	return truncate(base, nodefile.TitleMax-4)
}

// readHead is a file's first 512 bytes, what its type is sniffed from.
func readHead(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, err
	}
	return head[:n], nil
}

// swapAttachments is a property's value with each attachment's id
// replaced by to's.
func swapAttachments(v any, to func(string) string) any {
	one := func(x any) any {
		if s, ok := x.(string); ok && attachmentID.MatchString(strings.TrimSpace(s)) {
			return to(strings.TrimSpace(s))
		}
		return x
	}
	if xs, ok := v.([]any); ok {
		out := make([]any, len(xs))
		for i, x := range xs {
			out[i] = one(x)
		}
		return out
	}
	return one(v)
}
