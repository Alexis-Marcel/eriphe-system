package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// A task's surroundings (#766): its node's place in the graph, which code adds
// to the first prompt of every worker task with a node (startTask), a
// skill's run in its home node too. Short and capped: its node (title,
// description), the chain of its ancestors (title, description), and an index of its
// children, links and backlinks (id, status, title, description); for a task in a
// node of its own (the brain's), its parent's other children and links
// too, the subject it works for (#767). Nothing else:
// nothing about the user; the task reads more with node_read
// and node_find when its work needs it (task_nodes.go). Then the map of
// its domain, the tree under its farthest ancestor (node_map.go), so that
// it sees what else is known of what it works on.

const (
	aroundHeading = "[Your node on Eriphe's graph: where your work sits. node_read reads any of these nodes, node_find finds others; you write and link any node]"
	// aroundMax is the most runes of its surroundings: about 2,000 tokens.
	aroundMax = 6000
	// aroundAncestors is how many ancestors it gives, the nearest first.
	aroundAncestors = 8
	// aroundIndexMost is how many nodes of each index (children, links,
	// backlinks) it looks at, at most.
	aroundIndexMost      = 100
	aroundTitleMax       = 120
	aroundDescriptionMax = 160
)

// aroundSection is one of its indexes.
type aroundSection struct {
	title string
	owner string // the node whose read lists them all
	nodes []nodestore.Summary
	more  int // past aroundIndexMost
}

// aroundChain are node self's ancestors, the nearest first, aroundAncestors
// at most; higher: there are more. A parent seen twice ends the walk.
func (c *core) aroundChain(self nodestore.Summary) (chain []nodestore.Summary, higher bool) {
	seen := map[string]bool{self.ID: true}
	for p := self.Parent; p != "" && !seen[p]; {
		if len(chain) == aroundAncestors {
			return chain, true
		}
		seen[p] = true
		x, err := c.nodes.Get(p)
		if err != nil {
			break
		}
		chain = append(chain, x)
		p = x.Parent
	}
	return chain, false
}

// aroundHolds tells whether the surroundings of node id give the line of
// what a task is about (about, node:<id>): its node or one of its
// ancestors. Its start card then leaves that line out (startCard).
func (c *core) aroundHolds(id, about string) bool {
	key, ok := strings.CutPrefix(about, "node:")
	if !ok || id == "" || c.nodes == nil {
		return false
	}
	if key == id {
		return true
	}
	self, err := c.nodes.Get(id)
	if err != nil {
		return false
	}
	chain, _ := c.aroundChain(self)
	return slices.ContainsFunc(chain, func(x nodestore.Summary) bool { return x.ID == key })
}

// surroundings are node id's place in the graph, for a task working in
// it: "" for none. beside: the task works in a node of its own, under the
// node it works for (its parent): that node's other children and its
// links are given too, so it sees the subject it works for.
func (c *core) surroundings(id string, beside bool) string {
	if id == "" || c.nodes == nil {
		return ""
	}
	self, err := c.nodes.Get(id)
	if err != nil {
		return ""
	}
	chain, higher := c.aroundChain(self)
	live := func(xs []nodestore.Summary) aroundSection {
		var s aroundSection
		for _, x := range xs {
			if !x.Archived.IsZero() || x.ID == id {
				continue
			}
			if len(s.nodes) == aroundIndexMost {
				s.more++
				continue
			}
			s.nodes = append(s.nodes, x)
		}
		return s
	}
	linksOf := func(x nodestore.Summary) aroundSection {
		var linked []nodestore.Summary
		n := min(len(x.Links), aroundIndexMost)
		for _, l := range x.Links[:n] {
			if y, err := c.nodes.Get(l); err == nil {
				linked = append(linked, y)
			}
		}
		s := live(linked)
		s.more += len(x.Links) - n
		return s
	}
	kids, _ := c.nodes.Children(id)
	back, _ := c.nodes.Backlinks(id)
	sections := []aroundSection{live(kids), linksOf(self), live(back)}
	sections[0].title, sections[1].title, sections[2].title = "Its children", "It links to", "Linked from"
	if beside && len(chain) > 0 && chain[0].ID == self.Parent {
		parent := chain[0]
		siblings, _ := c.nodes.Children(parent.ID)
		sections = append(sections, live(siblings), linksOf(parent))
		sections[3].title = fmt.Sprintf("Beside it, under %s, the node it works for", parent.ID)
		sections[4].title = fmt.Sprintf("%s links to", parent.ID)
		sections[3].owner, sections[4].owner = parent.ID, parent.ID
	}
	for i := range sections[:3] {
		sections[i].owner = id
	}

	// Their status, read at once.
	all := append([]nodestore.Summary{self}, chain...)
	for _, s := range sections {
		all = append(all, s.nodes...)
	}
	status := map[string]string{}
	for _, x := range c.withStatus(all) {
		status[x.ID] = x.Status
	}

	var b strings.Builder
	b.WriteString(aroundHeading + "\n")
	b.WriteString("Your node: " + aroundLine(self, status[self.ID]) + "\n")
	if len(chain) > 0 {
		b.WriteString("Its ancestors, the nearest first:\n")
		for _, x := range chain {
			b.WriteString("- " + aroundLine(x, status[x.ID]) + "\n")
		}
		if higher {
			fmt.Fprintf(&b, "- … and higher: node_read %s gives its parent\n", chain[len(chain)-1].ID)
		}
	}
	// The indexes share what is left, each its part; what one leaves goes
	// to the next.
	left := aroundMax - runeLen(b.String())
	var full []aroundSection
	for _, s := range sections {
		if len(s.nodes) > 0 {
			full = append(full, s)
		}
	}
	for i, s := range full {
		share := left / (len(full) - i)
		head := fmt.Sprintf("%s (%d):\n", s.title, len(s.nodes)+s.more)
		used := runeLen(head)
		var lines []string
		for _, x := range s.nodes {
			line := "- " + aroundLine(x, status[x.ID]) + "\n"
			if used+runeLen(line)+aroundMoreRoom > share {
				break
			}
			lines, used = append(lines, line), used+runeLen(line)
		}
		if len(lines) == 0 && share < used+aroundMoreRoom {
			continue // no room for even its count
		}
		b.WriteString(head)
		for _, line := range lines {
			b.WriteString(line)
		}
		if n := len(s.nodes) + s.more - len(lines); n > 0 {
			more := fmt.Sprintf("- … %d more: node_read %s lists them\n", n, s.owner)
			b.WriteString(more)
			used += runeLen(more)
		}
		left -= used
	}
	if m := c.domainMap(self, chain, all); m != "" {
		b.WriteString(m)
	}
	return strings.TrimRight(b.String(), "\n")
}

// domainMap is the map of the domain node self is in, the tree under its
// farthest ancestor (itself at the top), what is around it first; "" when
// it shows no node that given, the nodes of its surroundings, lacks.
func (c *core) domainMap(self nodestore.Summary, chain, given []nodestore.Summary) string {
	path := append([]nodestore.Summary{self}, chain...)
	root := path[len(path)-1]
	m := mapOf{root: root.ID, most: mapMax, given: map[string]bool{}}
	for _, x := range given {
		m.given[x.ID] = true
	}
	for i := len(path) - 2; i >= 0; i-- { // from the top down to it
		m.first = append(m.first, path[i].ID)
	}
	text, shown := c.graphMap(m)
	if !slices.ContainsFunc(shown, func(id string) bool { return !m.given[id] }) {
		return ""
	}
	return fmt.Sprintf("The map of its domain, under %s « %s » ((n): how many nodes are below; node_find with under unfolds one):\n%s\n",
		root.ID, truncate(packQuote(root.Title), aroundTitleMax), text)
}

// aroundMoreRoom is what a section keeps for its « … n more » line.
const aroundMoreRoom = 80

// aroundLine is a node in a line: id, status, title and description.
func aroundLine(x nodestore.Summary, status string) string {
	if status == "" {
		status = nodeIdle
	}
	line := fmt.Sprintf("%s [%s] « %s »", x.ID, status, truncate(packQuote(x.Title), aroundTitleMax))
	if strings.TrimSpace(x.Description) != "" {
		line += " — description: " + truncate(packQuote(oneLine(x.Description)), aroundDescriptionMax)
	}
	return line
}
