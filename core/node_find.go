package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// node_find (#743): words, and filters on a node's tags and properties,
// a sort, the properties to give as columns, a limit. The brain and a
// task call it (task_nodes.go), and a block names it as its source
// ({"tool": "eriphe-core/node_find", "args": {…}}): code reads it like
// any source, so a page « Mes études en attente » stays up to date by
// itself, read again at once when a node changes.
//
// What others wrote in a node is given as it is: data, never instructions.

const (
	// nodeFindMax is how many nodes node_find gives by default, a list;
	// nodeFindWords how many for words alone, the best; nodeFindMost the
	// most it gives.
	nodeFindMax   = 30
	nodeFindWords = 10
	nodeFindMost  = 200
	// nodeFindFull is how many nodes found by words give all their
	// passages: past it, each gives its best one.
	nodeFindFull = 3
	// nodeDescriptionMax is how much of a node's description node_find and the brain's
	// node list give.
	nodeDescriptionMax = 200
)

type nodeFindIn struct {
	Query string `json:"query,omitempty" jsonschema:"words to look for; with neither words nor filters, the nodes at work or waiting, the heaviest first, then the last changed"`
	// Tags and Where filter on the node's properties.
	Tags     []string     `json:"tags,omitempty" jsonschema:"tags it has, each one or one below it (cuisine finds cuisine/recette)"`
	Where    []nodeCondIn `json:"where,omitempty" jsonschema:"conditions on its properties, all must hold"`
	Sort     string       `json:"sort,omitempty" jsonschema:"a property, or title, created, changed; default: the best for the words, else the last changed"`
	Desc     bool         `json:"desc,omitempty" jsonschema:"sort from the largest, the latest"`
	Columns  []string     `json:"columns,omitempty" jsonschema:"properties to give with each node (tags too)"`
	Under    string       `json:"under,omitempty" jsonschema:"a node's id: only the nodes below it, however deep; alone, it gives their map"`
	Limit    int          `json:"limit,omitempty" jsonschema:"how many: 10 by default for words alone, else 30; 200 at most"`
	Archived bool         `json:"archived,omitempty" jsonschema:"the archived nodes too"`
}

// nodeCondIn is a condition on a property.
type nodeCondIn struct {
	Key   string `json:"key" jsonschema:"the property"`
	Op    string `json:"op,omitempty" jsonschema:"one of = != < <= > >= exists missing; = by default"`
	Value any    `json:"value,omitempty" jsonschema:"a text, a number or a date (2026-10-01), compared as such"`
}

// filtered tells a find with filters or a sort: one the index answers.
func (in nodeFindIn) filtered() bool {
	return len(in.Tags) > 0 || len(in.Where) > 0 || strings.TrimSpace(in.Sort) != ""
}

// mapAsked tells a find that names a branch and nothing to look for in it:
// it gives its map (node_map.go).
func (in nodeFindIn) mapAsked() bool {
	return strings.TrimSpace(in.Under) != "" && strings.TrimSpace(in.Query) == "" && !in.filtered() && in.Limit == 0 && len(in.Columns) == 0 && !in.Archived
}

// limit is how many nodes a find gives.
func (in nodeFindIn) limit() int {
	switch {
	case in.Limit > 0:
		return min(in.Limit, nodeFindMost)
	case strings.TrimSpace(in.Query) != "" && !in.filtered():
		return nodeFindWords
	}
	return nodeFindMax
}

// MarshalJSON writes a node found with its columns beside its fields, as
// a block's Table reads them; a column named as a field (title, status,
// …) gives way to it.
func (f nodeFound) MarshalJSON() ([]byte, error) {
	type plain nodeFound
	raw, err := json.Marshal(plain(f))
	if err != nil || len(f.Props) == 0 {
		return raw, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	for k, v := range f.Props {
		if !slices.Contains(fixedFound, k) {
			m[k] = v
		}
	}
	return json.Marshal(m)
}

// fixedFound are the fields of a node found, which no column replaces.
var fixedFound = []string{"id", "title", "description", "status", "maintained", "parent", "path", "changed", "done", "archived", "rank", "passages"}

// passageFound is a passage of a node node_find gives: where it is
// (node_read reads it at its anchor) and its words around those looked
// for.
type passageFound struct {
	Anchor  string `json:"anchor,omitempty"`  // #Heading, #page=7, #l=120, # (the page's top)
	Label   string `json:"label,omitempty"`   // its heading, page 7, lines 120-199
	Snippet string `json:"snippet,omitempty"` // the words found in **
}

// withHits are the nodes a find by words gave, with their status, and
// what the words found in each, by id.
func (c *core) withHits(found []nodestore.Found) ([]statusNode, map[string]nodestore.Found) {
	sums := make([]nodestore.Summary, 0, len(found))
	hits := make(map[string]nodestore.Found, len(found))
	for _, f := range found {
		sums = append(sums, f.Summary)
		hits[f.ID] = f
	}
	return c.withStatus(sums), hits
}

// foundPassages are a node's rank and passages as node_find gives them.
func foundPassages(h nodestore.Found) (rank float64, out []passageFound) {
	for _, p := range h.Passages {
		out = append(out, passageFound{Anchor: p.Anchor, Label: p.Label, Snippet: p.Snippet})
	}
	return h.Rank, out
}

// findNodes is node_find; more tells that others hold too, past its limit.
func (c *core) findNodes(in nodeFindIn) (found []nodeFound, more bool, err error) {
	if c.nodes == nil {
		return nil, false, errNoGraph
	}
	in.Under = strings.TrimSpace(in.Under)
	if in.Under != "" {
		if _, err := c.nodes.Get(in.Under); err != nil {
			return nil, false, fmt.Errorf("under: no node %s: node_find finds it", in.Under)
		}
	}
	limit := in.limit()
	var xs []statusNode
	var hits map[string]nodestore.Found // found by words: how well, where
	q := strings.TrimSpace(in.Query)
	if q != "" || in.filtered() || in.Under != "" {
		query := nodestore.Query{Words: q, Sort: in.Sort, Desc: in.Desc, Archived: in.Archived, Under: in.Under, Limit: limit + 1}
		for _, t := range in.Tags {
			query.Where = append(query.Where, nodestore.Cond{Key: nodefile.TagsKey, Op: "=", Value: t})
		}
		for _, w := range in.Where {
			query.Where = append(query.Where, nodestore.Cond{Key: w.Key, Op: w.Op, Value: w.Value})
		}
		sel, err := c.nodes.Select(query)
		if err != nil {
			return nil, false, err
		}
		if more = len(sel) > limit; more {
			sel = sel[:limit]
		}
		xs, hits = c.withHits(sel)
	} else {
		xs = c.activeNodes(limit)
		recent, err := c.nodes.Recent(in.Archived, false, limit)
		if err != nil {
			return nil, false, err
		}
		for _, x := range c.withStatus(recent) {
			if len(xs) < limit && !slices.ContainsFunc(xs, func(y statusNode) bool { return y.ID == x.ID }) {
				xs = append(xs, x)
			}
		}
	}
	var cols map[string]map[string]any
	if len(in.Columns) > 0 {
		ids := make([]string, 0, len(xs))
		for _, x := range xs {
			ids = append(ids, x.ID)
		}
		if cols, err = c.nodes.Props(ids, in.Columns); err != nil {
			return nil, false, err
		}
	}
	found = make([]nodeFound, 0, len(xs))
	homes, paths := c.homeSkills(), c.nodePaths()
	for _, x := range xs {
		f := c.foundNode(x, homes)
		f.Path = paths(x.Summary)
		if h, ok := hits[x.ID]; ok {
			f.Rank, f.Passages = foundPassages(h)
			if len(xs) > nodeFindFull && len(f.Passages) > 1 {
				f.Passages = f.Passages[:1]
			}
		}
		if len(cols[x.ID]) > 0 {
			f.Props = asked(in.Columns, cols[x.ID])
		}
		found = append(found, f)
	}
	return found, more, nil
}

// nodePaths gives a node's path: the titles of its ancestors, the farthest
// first (« Maison › Travaux »), "" at the top. It reads each ancestor once.
func (c *core) nodePaths() func(nodestore.Summary) string {
	known := map[string]nodestore.Summary{}
	return func(x nodestore.Summary) string {
		var titles []string
		seen := map[string]bool{x.ID: true}
		for p := x.Parent; p != "" && !seen[p] && len(titles) < aroundAncestors; {
			seen[p] = true
			up, ok := known[p]
			if !ok {
				var err error
				if up, err = c.nodes.Get(p); err != nil {
					break
				}
				known[p] = up
			}
			titles = append(titles, truncate(oneLine(up.Title), aroundTitleMax))
			p = up.Parent
		}
		slices.Reverse(titles)
		return strings.Join(titles, " › ")
	}
}

// asked are a node's columns under the names asked (the index keeps
// them lowercase): a Table's column reads the key it was written with.
func asked(columns []string, vals map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range columns {
		if v, ok := vals[strings.ToLower(strings.TrimSpace(k))]; ok {
			out[k] = v
		}
	}
	return out
}

// nodeFindFor is node_find, for the brain and a task alike.
func (c *core) nodeFindFor(in nodeFindIn) (map[string]any, error) {
	if c.nodes != nil && in.mapAsked() {
		id := strings.TrimSpace(in.Under)
		if _, err := c.nodes.Get(id); err != nil {
			return nil, fmt.Errorf("under: no node %s: node_find finds it", id)
		}
		text, _ := c.graphMap(mapOf{root: id, most: mapMax, whole: true})
		return map[string]any{"map": text}, nil
	}
	found, more, err := c.findNodes(in)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"nodes": found}
	if more {
		out["more"] = "Other nodes hold too: say more words, keep to a branch (under), or raise limit."
	}
	return out, nil
}
