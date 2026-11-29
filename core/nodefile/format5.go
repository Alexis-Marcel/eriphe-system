package nodefile

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Format 4 → 5: a node may carry a file, and goal becomes description.
//
// Until format 4 a node's files were its media, in the repository
// (files/<id>/med_<32 hex>.<ext>, images and PDF), named in the node by
// media:<name>, in a property's value (shown as the node's picture) or in
// its page (![words](media:<name>), shown; [words](media:<name>), a link).
// From format 5 each becomes a file node of its own: a node that carries
// the file, whose bytes the store copies into the nodes' files (never
// removing them from the repository). This conversion is the part that is
// a function of one file's bytes:
//
//   - goal: is written description:;
//   - a property whose name format 5 takes (description, file, file_type,
//     file_size, in any case) is kept under another name: <name>_old
//     (<name>_old2, … when taken), never lost nor read as code's;
//   - each media:<name> becomes a link to its file node, by the title
//     OldMediaOf gives it: [[Title]] in a property, ![[Title]] where the
//     page showed it, [[Title|words]] for a link, [[Title]] elsewhere;
//     nothing in a code span or a fenced block changes.
//
// The store makes the file nodes (nodestore's media.go), with the ids and
// titles OldMediaOf gives: the same bytes always give the same ids and
// titles, so that a conversion made again, or a version of the history
// converted in memory, links the same nodes.

// OldMedia is one of a format-4 node's media files, as format 5 makes it a
// file node.
type OldMedia struct {
	Name  string // its name in the repository's files/<owner>/: med_<32 hex>.<ext>
	ID    string // its file node's id (MediaNodeID)
	Title string // its file node's title, which the owner's links name
	// Kind is image or pdf, from its name's extension.
	Kind string
	// Named tells a media the owner names (a property, its page); one
	// found only in its folder is not.
	Named bool
}

// oldMediaName is a format-4 media file's name.
var oldMediaName = regexp.MustCompile(`^med_[0-9a-f]{32}\.(png|jpg|gif|webp|pdf)$`)

// OldMediaName tells whether name is a format-4 media file's name.
func OldMediaName(name string) bool { return oldMediaName.MatchString(name) }

const oldMediaRef = `media:(med_[0-9a-f]{32}\.(?:png|jpg|gif|webp|pdf))`

var (
	// oldMediaImage is ![words](media:<name>), oldMediaLink [words](media:<name>),
	// oldMediaBare media:<name> anywhere else.
	oldMediaImage = regexp.MustCompile(`!\[((?:[^\[\]\\]|\\.)*)\]\(\s*` + oldMediaRef + `\s*\)`)
	oldMediaLink  = regexp.MustCompile(`\[((?:[^\[\]\\]|\\.)*)\]\(\s*` + oldMediaRef + `\s*\)`)
	oldMediaBare  = regexp.MustCompile(oldMediaRef)
	// oldMediaValue is a property's value that names a media.
	oldMediaValue = regexp.MustCompile(`^\s*` + oldMediaRef + `\s*$`)
)

// MediaNodeID is the id of the file node a format-4 node's media becomes:
// made from the owner's id and the media's name, so that it is the same
// at every conversion.
func MediaNodeID(owner, name string) string {
	sum := sha256.Sum256([]byte("media:" + owner + "/" + name))
	return hex.EncodeToString(sum[:])[:20]
}

// takenKeys are the fields format 5 adds: a property so named in format 4
// is kept under another name.
var takenKeys = []string{"description", "file", "file_type", "file_size"}

// OldMediaOf are the media of a format-4 node's file raw: those it names,
// in the order it names them (its properties, then its page), then those
// of present (the names in its folder) it does not name, sorted. Each
// with its file node's id and title, unique in the node:
//
//   - the words of the page's first ![words] or [words] that names it;
//   - else the name of the first property that names it: « photo · Chemise »;
//   - else what it is: « image · Chemise », « document · Chemise ».
func OldMediaOf(raw []byte, present []string) ([]OldMedia, error) {
	_, yml, body, err := splitFront(raw)
	if err != nil {
		return nil, err
	}
	top, err := frontMapping(yml)
	if err != nil {
		return nil, err
	}
	var id, title string
	for i := 0; i+1 < len(top.Content); i += 2 {
		switch top.Content[i].Value {
		case "id":
			id = top.Content[i+1].Value
		case "title":
			title = top.Content[i+1].Value
		}
	}
	if !IDOK(id) {
		return nil, fmt.Errorf("front matter: id %q is not a node's id", id)
	}
	type found struct {
		name, words, key string
	}
	var order []found
	at := map[string]int{}
	see := func(name, words, key string) {
		if i, ok := at[name]; ok {
			if order[i].words == "" && words != "" {
				order[i].words = words
			}
			return
		}
		at[name] = len(order)
		order = append(order, found{name, words, key})
	}
	for i := 0; i+1 < len(top.Content); i += 2 {
		k := top.Content[i].Value
		if slices.Contains(known, k) || k == "goal" {
			continue
		}
		eachScalar(top.Content[i+1], func(v *yaml.Node) {
			if m := oldMediaValue.FindStringSubmatch(v.Value); m != nil {
				see(m[1], "", k)
			}
		})
	}
	outsideCode(string(body), func(s string) string {
		for _, re := range []*regexp.Regexp{oldMediaImage, oldMediaLink} {
			for _, m := range re.FindAllStringSubmatch(s, -1) {
				see(m[2], unescape(m[1]), "")
			}
			s = re.ReplaceAllString(s, "")
		}
		for _, m := range oldMediaBare.FindAllStringSubmatch(s, -1) {
			see(m[1], "", "")
		}
		return s
	})
	named := len(order)
	rest := slices.Clone(present)
	slices.Sort(rest)
	for _, name := range rest {
		if OldMediaName(name) {
			see(name, "", "")
		}
	}
	owner := titleWords(title)
	used := map[string]bool{}
	out := make([]OldMedia, 0, len(order))
	for i, f := range order {
		kind := "image"
		if path.Ext(f.name) == ".pdf" {
			kind = "pdf"
		}
		var base string
		switch {
		case titleWords(f.words) != "":
			base = titleWords(f.words)
		case f.key != "":
			base = titleWords(f.key) + " · " + owner
		case kind == "pdf":
			base = "document · " + owner
		default:
			base = "image · " + owner
		}
		t := uniqueTitle(strings.TrimSuffix(strings.TrimSpace(base), " ·"), used)
		out = append(out, OldMedia{Name: f.name, ID: MediaNodeID(id, f.name), Title: t, Kind: kind, Named: i < named})
	}
	return out, nil
}

// toFile turns format 4 into format 5 (above): goal becomes description,
// a property whose name format 5 takes is kept under another, and each
// media:<name> becomes a link to its file node.
func toFile(raw []byte) ([]byte, error) {
	media, err := OldMediaOf(raw, nil)
	if err != nil {
		return nil, err
	}
	titles := make(map[string]string, len(media))
	for _, m := range media {
		titles[m.Name] = m.Title
	}
	front, yml, body, err := splitFront(raw)
	if err != nil {
		return nil, err
	}
	top, doc, err := frontDoc(yml)
	if err != nil {
		return nil, err
	}
	changed := false
	if len(keepAside(top)) > 0 {
		changed = true
	}
	for i := 0; i+1 < len(top.Content); i += 2 {
		k, v := top.Content[i], top.Content[i+1]
		if k.Value == "goal" {
			k.Value = "description"
			changed = true
			continue
		}
		if slices.Contains(known, k.Value) {
			continue
		}
		eachScalar(v, func(s *yaml.Node) {
			if m := oldMediaValue.FindStringSubmatch(s.Value); m != nil {
				s.Value, s.Tag, s.Style = "[["+titles[m[1]]+"]]", "!!str", yaml.DoubleQuotedStyle
				changed = true
			}
		})
	}
	newBody := outsideCode(string(body), func(s string) string {
		s = oldMediaImage.ReplaceAllStringFunc(s, func(x string) string {
			return "![[" + titles[oldMediaImage.FindStringSubmatch(x)[2]] + "]]"
		})
		s = oldMediaLink.ReplaceAllStringFunc(s, func(x string) string {
			m := oldMediaLink.FindStringSubmatch(x)
			words := strings.ReplaceAll(strings.TrimSpace(unescape(m[1])), "|", `\|`)
			if words == "" || strings.Contains(words, "]]") || strings.ContainsAny(words, "\r\n") {
				return "[[" + titles[m[2]] + "]]"
			}
			return "[[" + titles[m[2]] + "|" + words + "]]"
		})
		return oldMediaBare.ReplaceAllStringFunc(s, func(x string) string {
			return "[[" + titles[oldMediaBare.FindStringSubmatch(x)[1]] + "]]"
		})
	})
	if changed {
		var b bytes.Buffer
		enc := yaml.NewEncoder(&b)
		enc.SetIndent(2)
		if err := enc.Encode(doc); err != nil {
			return nil, fmt.Errorf("front matter: %w", err)
		}
		enc.Close()
		front = append(append([]byte("---\n"), b.Bytes()...), "---\n"...)
	}
	return append(append([]byte{}, front...), newBody...), nil
}

// keepAside renames in a front matter's mapping each property whose name
// format 5 takes, and gives the renames, old name: new name.
func keepAside(top *yaml.Node) [][2]string {
	keys := map[string]bool{}
	for i := 0; i+1 < len(top.Content); i += 2 {
		keys[strings.ToLower(top.Content[i].Value)] = true
	}
	var out [][2]string
	for i := 0; i+1 < len(top.Content); i += 2 {
		k := top.Content[i]
		for _, t := range takenKeys {
			if strings.EqualFold(k.Value, t) {
				was := k.Value
				k.Value = asideKey(k.Value, keys)
				out = append(out, [2]string{was, k.Value})
				break
			}
		}
	}
	return out
}

// KeptAside are the properties of a format-4 file the conversion to
// format 5 keeps under another name, each old name and new name: what the
// store reports.
func KeptAside(raw []byte) [][2]string {
	_, yml, _, err := splitFront(raw)
	if err != nil {
		return nil
	}
	top, err := frontMapping(yml)
	if err != nil {
		return nil
	}
	return keepAside(top)
}

// frontDoc reads a front matter's YAML: its document and its mapping.
func frontDoc(yml []byte) (*yaml.Node, *yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(yml, &doc); err != nil {
		return nil, nil, fmt.Errorf("front matter: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil, errors.New("front matter: a mapping of fields (id, title, …)")
	}
	return doc.Content[0], &doc, nil
}

func frontMapping(yml []byte) (*yaml.Node, error) {
	top, _, err := frontDoc(yml)
	return top, err
}

// eachScalar calls fn on a value's scalars: itself, or a list's.
func eachScalar(v *yaml.Node, fn func(*yaml.Node)) {
	switch v.Kind {
	case yaml.ScalarNode:
		fn(v)
	case yaml.SequenceNode:
		for _, e := range v.Content {
			if e.Kind == yaml.ScalarNode {
				fn(e)
			}
		}
	}
}

// asideKey is the name a property whose name format 5 takes is kept
// under: <name>_old, else <name>_old2, … one no field has.
func asideKey(key string, keys map[string]bool) string {
	for n := 1; ; n++ {
		k := key + "_old"
		if n > 1 {
			k += strconv.Itoa(n)
		}
		if !keys[strings.ToLower(k)] {
			keys[strings.ToLower(k)] = true
			return k
		}
	}
}

// titleWords are words made fit for a title a link names: one line,
// without what a [[link]] reads (brackets, |, #, ^, \), its spaces one
// each.
func titleWords(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case strings.ContainsRune("[]|#^\\", r), unicode.IsControl(r):
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// uniqueTitle is base made unique among used (by LinkKey) with « 2 »,
// « 3 »…, TitleMax runes at most.
func uniqueTitle(base string, used map[string]bool) string {
	if base == "" {
		base = "image"
	}
	for n := 1; ; n++ {
		suffix := ""
		if n > 1 {
			suffix = " " + strconv.Itoa(n)
		}
		t := base
		if utf8.RuneCountInString(t)+utf8.RuneCountInString(suffix) > TitleMax {
			r := []rune(t)
			t = strings.TrimSpace(string(r[:TitleMax-utf8.RuneCountInString(suffix)]))
		}
		t += suffix
		if k := LinkKey(t); !used[k] {
			used[k] = true
			return t
		}
	}
}

// unescape is Markdown words with their backslash escapes read.
func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// outsideCode is text with fn applied to each piece outside code: not in a
// fenced block, nor in a code span; the code keeps its bytes.
func outsideCode(text string, fn func(string) string) string {
	var out strings.Builder
	fence := ""
	for rest := text; rest != ""; {
		line, next, _ := strings.Cut(rest, "\n")
		nl := len(line) < len(rest)
		rest = next
		t := strings.TrimSpace(line)
		switch {
		case fence != "":
			if n := runLen(t, 0, fence[0]); n >= len(fence) && strings.TrimSpace(t[n:]) == "" {
				fence = ""
			}
			out.WriteString(line)
		case fenceRe.MatchString(t):
			m := fenceRe.FindStringSubmatch(t)
			fence = m[1] + m[2]
			out.WriteString(line)
		default:
			out.WriteString(outsideSpans(line, fn))
		}
		if nl {
			out.WriteString("\n")
		}
	}
	return out.String()
}

// outsideSpans is a line with fn applied outside its code spans.
func outsideSpans(line string, fn func(string) string) string {
	var out strings.Builder
	from := 0
	for i := 0; i < len(line); {
		if line[i] == '\\' {
			i += 2
			continue
		}
		if line[i] != '`' {
			i++
			continue
		}
		n := runLen(line, i, '`')
		end := -1
		for j := i + n; j < len(line); {
			if line[j] != '`' {
				j++
				continue
			}
			m := runLen(line, j, '`')
			if m == n {
				end = j + m
				break
			}
			j += m
		}
		if end < 0 {
			i += n
			continue
		}
		out.WriteString(fn(line[from:i]))
		out.WriteString(line[i:end])
		from, i = end, end
	}
	out.WriteString(fn(line[min(from, len(line)):]))
	return out.String()
}
