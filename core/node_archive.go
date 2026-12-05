package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Eriphe archives nodes with the user's yes (#878). When the user asks it
// to tidy the graph, the brain may propose to set nodes aside: node_archive
// raises one card for the whole tidy-up, which lists every node it would
// archive (those below each included: an archive takes the nodes under
// it), and its Archiver archives them all, the brain recorded as who
// archived. Nothing is archived without that yes: archiveNode still takes
// the user alone, and only the yes of an archive card reaches the store
// with the brain as author (archiveApproved). An archive loses nothing:
// the user reopens a node from the archives, as one they archived. There
// is no delete.

const archiveProposalsSchema = `CREATE TABLE IF NOT EXISTS archive_proposals (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  nodes TEXT NOT NULL,          -- the nodes named, JSON
  every TEXT NOT NULL,          -- they and the live nodes below them, as listed on the card, JSON
  why TEXT NOT NULL DEFAULT '',
  tainted TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'proposed',
  result TEXT NOT NULL DEFAULT '', -- what came of the yes or no, told to the brain
  created INTEGER NOT NULL);`

func init() { extraSchema = append(extraSchema, archiveProposalsSchema) }

// cardArchive is the kind of an archive card.
const cardArchive = "archive"

// archiveMost is the most nodes one card archives, those below included:
// a card the user can read before saying yes.
const archiveMost = 200

type nodeArchiveIn struct {
	IDs []string `json:"ids" jsonschema:"the nodes to archive, each with the nodes under it"`
	Why string   `json:"why" jsonschema:"why, in one sentence in the user's language (doublons fusionnés, terminés depuis un mois)"`
}

func registerNodeArchiveTool(s *mcp.Server, c *core) {
	tool(s, "node_archive", "Propose to archive nodes, when the user asks you to tidy the graph: one card for them all, which lists each node and those under it (archived with it), and archives nothing before the user's yes. An archived node leaves the graph, keeps all it holds and comes back when the user reopens it; nothing is ever deleted. Merge a duplicate into the node that stays before you propose to archive it.",
		func(ctx context.Context, in nodeArchiveIn) (map[string]any, error) { return c.brainNodeArchive(in) })
}

// brainNodeArchive is node_archive: it proposes, never archives.
func (c *core) brainNodeArchive(in nodeArchiveIn) (map[string]any, error) {
	if c.nodes == nil {
		return nil, errNoGraph
	}
	why := truncate(oneLine(in.Why), notifyWhyMax)
	if why == "" {
		return nil, errors.New("why is needed")
	}
	var named []string
	for _, raw := range in.IDs {
		sum, err := c.brainNode(raw)
		if err != nil {
			return nil, err
		}
		if !sum.Archived.IsZero() {
			return nil, fmt.Errorf("%s is archived already", sum.ID)
		}
		if !slices.Contains(named, sum.ID) {
			named = append(named, sum.ID)
		}
	}
	if len(named) == 0 {
		return nil, errors.New("ids: the nodes to archive")
	}
	tops, every, err := c.archiveSet(named)
	if err != nil {
		return nil, err
	}
	if len(every) > archiveMost {
		return nil, fmt.Errorf("%d nodes with those below them: at most %d a card, propose fewer", len(every), archiveMost)
	}
	rawTops, _ := json.Marshal(tops)
	rawEvery, _ := json.Marshal(every)
	res, err := c.store.db.Exec(`INSERT INTO archive_proposals (nodes, every, why, tainted, created) VALUES (?, ?, ?, ?, ?)`,
		string(rawTops), string(rawEvery), why, strings.Join(c.turnTaint(), ", "), time.Now().Unix())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	card := c.cardProposed(cardArchive, id)
	return map[string]any{"proposed": id, "card": card, "nodes": len(every),
		"note": "Only proposed: nothing is archived before the user's yes. " + cardNote(c.conf().User) + " Do not say they are archived."}, nil
}

// archiveSet are the nodes named, but those below another one named
// (archived with it), and every live node an archive of them takes, the
// named first.
func (c *core) archiveSet(named []string) (tops, every []string, err error) {
	below := map[string][]string{}
	for _, id := range named {
		ids, err := c.nodes.Below(id)
		if err != nil {
			return nil, nil, err
		}
		below[id] = ids
	}
	for _, id := range named {
		under := false
		for _, other := range named {
			if other != id && slices.Contains(below[other], id) {
				under = true
				break
			}
		}
		if !under {
			tops = append(tops, id)
		}
	}
	for _, top := range tops {
		for _, id := range below[top] {
			if sum, err := c.nodes.Get(id); err == nil && sum.Archived.IsZero() && !slices.Contains(every, id) {
				every = append(every, id)
			}
		}
	}
	return tops, every, nil
}

// archiveProposal is an archive card's proposal as kept.
type archiveProposal struct {
	ID                  int64
	Nodes, Every        []string
	Why, Tainted, State string
	Result              string
}

func (c *core) archiveProposalOf(id int64) (archiveProposal, error) {
	p := archiveProposal{ID: id}
	var nodes, every string
	err := c.store.db.QueryRow(`SELECT nodes, every, why, tainted, state, result FROM archive_proposals WHERE id = ?`, id).
		Scan(&nodes, &every, &p.Why, &p.Tainted, &p.State, &p.Result)
	if err != nil {
		return p, err
	}
	json.Unmarshal([]byte(nodes), &p.Nodes)
	json.Unmarshal([]byte(every), &p.Every)
	return p, nil
}

// archiveCard reads an archive card's proposal: its text says how many
// nodes, its summary each node named, its title marked when it may be
// someone else's words, with how many go with it and whether its work
// stops. Code's words, but the brain's why.
func (c *core) archiveCard(p proposal) proposal {
	x, err := c.archiveProposalOf(p.ID)
	if err != nil {
		return p
	}
	p.Pending, p.Tainted, p.Why = x.State == startProposed, x.Tainted, x.Why
	switch x.State {
	case startApproved:
		p.Outcome = cardApproved
	case startRejected:
		p.Outcome = cardRejected
	}
	p.text = func(lang string) string {
		if len(x.Every) == 1 {
			return tr(lang, "card.archive.one")
		}
		return fmt.Sprintf(tr(lang, "card.archive.n"), len(x.Every))
	}
	p.summary = func(lang string) []string {
		var out []string
		for _, id := range x.Nodes {
			title, ext := c.titleOfNode(id)
			line := markedWords(cmpOr(title, id), ext, lang)
			switch n := c.liveBelow(id, x.Every); {
			case n == 1:
				line += " · " + tr(lang, "card.archive.with1")
			case n > 1:
				line += " · " + fmt.Sprintf(tr(lang, "card.archive.with"), n)
			}
			out = append(out, line)
		}
		switch n := c.working(x.Every); {
		case n == 1:
			out = append(out, tr(lang, "card.archive.working1"))
		case n > 1:
			out = append(out, fmt.Sprintf(tr(lang, "card.archive.working"), n))
		}
		return out
	}
	return p
}

// liveBelow is how many nodes of every are under id.
func (c *core) liveBelow(id string, every []string) int {
	ids, err := c.nodes.Below(id)
	if err != nil {
		return 0
	}
	n := 0
	for _, nid := range ids[1:] {
		if slices.Contains(every, nid) {
			n++
		}
	}
	return n
}

// working is how many of ids have work going on, which an archive stops:
// steps not settled, or a task not over.
func (c *core) working(ids []string) int {
	n := 0
	for _, id := range ids {
		if w, ok := c.work(id); ok && w.State != workDone && w.State != workStopped || c.taskAtWork(id) {
			n++
		}
	}
	return n
}

// taskAtWork tells a node one of whose tasks still runs or waits to.
func (c *core) taskAtWork(id string) bool {
	for _, task := range c.nodeTasks(id) {
		if t, err := c.store.task(task); err == nil && (t.State == statePending || t.State == stateRunning || t.State == stateWaitingPermission) {
			return true
		}
	}
	return false
}

func (c *core) proposedArchives() []int64 {
	return c.store.ids(`SELECT id FROM archive_proposals WHERE state = ? ORDER BY id`, startProposed)
}

// decideArchive is the user's answer to an archive card. A yes archives
// the nodes it listed, but not when one of them got a live node below it
// the card did not list: none is archived unseen, and the brain is told
// to propose again. A node the user archived meanwhile is left as it is.
// It runs under cardMu: the archive itself, which withdraws the cards of
// the nodes (cardMu too), runs after it (archiveApproved).
func (c *core) decideArchive(id int64, yes bool) error {
	x, err := c.archiveProposalOf(id)
	if err != nil {
		return errCardDecided
	}
	state, result := startRejected, "rien n'est archivé"
	var tops []string
	if yes {
		state, result = startApproved, "les nœuds sont archivés"
		live := []string{}
		for _, top := range x.Nodes {
			if sum, err := c.nodes.Get(top); err == nil && sum.Archived.IsZero() {
				live = append(live, top)
			}
		}
		_, every, err := c.archiveSet(live)
		if err != nil {
			return err
		}
		for _, nid := range every {
			if !slices.Contains(x.Every, nid) {
				state, result = startRejected, "rien n'est archivé : des nœuds sont arrivés sous ceux de la carte depuis, que la carte ne listait pas ; propose à nouveau si c'est toujours utile"
				live = nil
				break
			}
		}
		tops = live
	}
	if _, err := c.store.db.Exec(`UPDATE archive_proposals SET state = ?, result = ? WHERE id = ? AND state = ?`, state, result, id, startProposed); err != nil {
		return err
	}
	if len(tops) > 0 {
		c.yeses.Add(1)
		go func() {
			defer c.yeses.Done()
			c.archiveApproved(tops)
		}()
	}
	return nil
}

// archiveApproved archives the nodes of an archive card the user said yes
// to, the brain as who archived: the one way the brain's archive reaches
// the store.
func (c *core) archiveApproved(ids []string) {
	for _, id := range ids {
		if err := c.archiveTree(context.Background(), id, byBrain); err != nil {
			log.Printf("archive %s: %v", id, err)
		}
	}
}

func (c *core) archiveTold(id int64, yes bool) cardTold {
	x, err := c.archiveProposalOf(id)
	if err != nil || x.Result == "" {
		if yes {
			return cardTold{Text: "les nœuds sont archivés."}
		}
		return cardTold{Text: "rien n'est archivé."}
	}
	return cardTold{Text: x.Result + "."}
}
