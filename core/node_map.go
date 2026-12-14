package main

import (
	"cmp"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// The map of the graph (#892): its nodes as a tree, a line each, id,
// title and description, so that an agent sees what exists before it
// looks for anything. Written by code from the index each time it is
// given, never kept: nobody maintains it. The brain's fresh session gets
// the top of the whole graph (brain_context.go), a task the domain it
// works in (task_surroundings.go), and node_find with under alone any
// branch.
//
// It is cut by whole lists, never in the middle of one: a node whose
// children are not shown says how many nodes are below it.

const (
	// mapMax is the most runes of a map.
	mapMax = 5000
	// mapBrainDepth is how many levels the brain's has.
	mapBrainDepth = 2
	// mapBrainDescription is the most runes of a description there: more
	// nodes, each said shorter.
	mapBrainDescription = 60
	// mapLeaves is the most leaves of a node a map lists: past it (the
	// outages of a service, the recipes of a book) they are a count.
	mapLeaves         = 12
	mapTitleMax       = 80
	mapDescriptionMax = 100
)

// mapOf says which map is asked.
type mapOf struct {
	root  string          // the branch's node; "" for the whole graph
	depth int             // how many levels below the root, 0 for all
	most  int             // runes
	short int             // runes of a description, mapDescriptionMax for 0
	long  bool            // a long list is folded only when it does not fit
	whole bool            // its first list is never folded, only cut where the room ends
	first []string        // nodes whose children are shown before any others'
	given map[string]bool // nodes the reader was given already: no description
}

// graphMap is a map of the graph, "" when there is nothing to show.
// shown are the nodes it lists, the root left out.
func (c *core) graphMap(m mapOf) (text string, shown []string) {
	if c.nodes == nil {
		return "", nil
	}
	xs, err := c.nodes.Graph()
	if err != nil {
		log.Printf("nodes: map: %v", err)
		return "", nil
	}
	nodes := map[string]nodestore.Summary{}
	for _, x := range xs {
		if x.FileType == "" && x.Archived.IsZero() {
			nodes[x.ID] = x
		}
	}
	kids := map[string][]string{}
	for id, x := range nodes {
		p := x.Parent
		if _, ok := nodes[p]; !ok {
			p = "" // its parent is gone: at the top
		}
		kids[p] = append(kids[p], id)
	}
	// How many nodes are below each; a loop made by hand ends there.
	below := map[string]int{}
	var count func(id string, on map[string]bool) int
	count = func(id string, on map[string]bool) int {
		if n, ok := below[id]; ok {
			return n
		}
		on[id] = true
		n := 0
		for _, k := range kids[id] {
			if !on[k] {
				n += 1 + count(k, on)
			}
		}
		delete(on, id)
		below[id] = n
		return n
	}
	for id := range nodes {
		count(id, map[string]bool{})
	}
	// The widest branches first, then the last changed.
	for _, list := range kids {
		slices.SortFunc(list, func(a, b string) int {
			return cmp.Or(cmp.Compare(below[b], below[a]), nodes[b].Updated.Compare(nodes[a].Updated), cmp.Compare(a, b))
		})
	}

	line := func(id string, level int) string {
		x := nodes[id]
		s := strings.Repeat("  ", level) + "- " + id + " « " + truncate(packQuote(x.Title), mapTitleMax) + " »"
		if below[id] > 0 {
			s += fmt.Sprintf(" (%d)", below[id])
		}
		if d := packQuote(oneLine(x.Description)); d != "" && !m.given[id] {
			s += " — " + truncate(d, cmp.Or(m.short, mapDescriptionMax))
		}
		return s + "\n"
	}
	more := func(level, n int) string {
		return fmt.Sprintf("%s- … +%d\n", strings.Repeat("  ", level), n)
	}

	// Which lists are shown: those asked first, then level by level, each
	// whole or not at all.
	type list struct {
		ids  []string
		rest int // its leaves left out
	}
	lists, level := map[string]list{}, map[string]int{m.root: 0}
	left := m.most
	open := func(id string) {
		at, ok := level[id]
		if _, done := lists[id]; done || !ok || len(kids[id]) == 0 || (m.depth > 0 && at >= m.depth) {
			return
		}
		sizeOf := func(l list) int {
			n := 0
			for _, k := range l.ids {
				n += runeLen(line(k, at))
			}
			if l.rest > 0 {
				n += runeLen(more(at, l.rest))
			}
			return n
		}
		l := list{ids: slices.Clone(kids[id])}
		size := sizeOf(l)
		branches := slices.DeleteFunc(slices.Clone(l.ids), func(k string) bool { return below[k] == 0 })
		if leaves := len(l.ids) - len(branches); leaves > mapLeaves && !(m.whole && id == m.root) && !(m.long && size <= left) {
			if len(branches) == 0 {
				return // its count says it
			}
			l = list{ids: branches, rest: leaves}
			size = sizeOf(l)
		}
		for m.whole && id == m.root && size > left && len(l.ids) > 0 {
			last := l.ids[len(l.ids)-1]
			l.ids = l.ids[:len(l.ids)-1]
			if l.rest == 0 {
				size += runeLen(more(at, len(kids[id])))
			}
			l.rest++
			size -= runeLen(line(last, at))
		}
		if size > left || len(l.ids) == 0 {
			return
		}
		left -= size
		lists[id] = l
		for _, k := range l.ids {
			if _, ok := level[k]; !ok {
				level[k] = at + 1
			}
		}
	}
	open(m.root)
	for _, id := range m.first {
		open(id)
	}
	for queue, seen := []string{m.root}, map[string]bool{m.root: true}; len(queue) > 0; queue = queue[1:] {
		open(queue[0])
		for _, k := range lists[queue[0]].ids {
			if !seen[k] {
				seen[k] = true
				queue = append(queue, k)
			}
		}
	}

	var b strings.Builder
	var write func(id string, at int)
	written := map[string]bool{m.root: true}
	write = func(id string, at int) {
		for _, k := range lists[id].ids {
			if written[k] {
				continue
			}
			written[k] = true
			shown = append(shown, k)
			b.WriteString(line(k, at))
			write(k, at+1)
		}
		if n := lists[id].rest; n > 0 {
			b.WriteString(more(at, n))
		}
	}
	write(m.root, 0)
	return strings.TrimRight(b.String(), "\n"), shown
}
