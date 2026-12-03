package main

import (
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
)

// The attention signal of a receipt: what a skill's run said deserves the
// user's attention, as a block of its receipt (receipt.go), before the
// draw_attention tool. Still read, it goes the one way: each of its refs on its
// node in the attention queue (attention.go), with who raised it. Nothing in a
// signal is trusted beyond its form: a ref of a kind not known, or a
// weight outside 1 to 5, is dropped and logged, never fatal.

// attentionSignal is one block: the objects it is about, how much they
// matter, why, and what Eriphe could say of them.
type attentionSignal struct {
	Refs   []string `json:"refs" jsonschema:"the objects it is about: node:<id> (it rises on the graph), card:<id>, task:<id>, or a key kind:slug (project:<name>, pr:<owner>/<repo>#<n>, alert:<id>…)"`
	Weight int      `json:"weight" jsonschema:"5 interrupts the user, 4 needs the user now, 3 matters today, 2 a glance, 1 background"`
	Why    string   `json:"why" jsonschema:"why it deserves attention, in the user's language, at most 80 characters"`
	Say    string   `json:"say,omitempty" jsonschema:"what Eriphe could tell the user of it, in the user's language, one sentence; optional"`
}

const (
	signalWhyMax  = 80 // runes
	signalSayMax  = 300
	signalsMax    = 20 // signals kept of one block
	signalRefsMax = 10 // refs kept of one signal
	signalRefMax  = 200
)

// attentionInstruction tells a skill's run how to draw the user's
// attention: the draw_attention tool, on the node where it wrote what deserves it.
const attentionInstruction = "When something deserves the user's attention, write it in its node (yours when it is about your work), then call draw_attention on that node with its weight: " +
	"5 is urgent (sent to the user at any hour), 4 needs them now and 3 matters today (both sent too, outside the quiet hours), 2 is a glance and 1 background (the graph only). " +
	"One call a thing, on its node. Call none when nothing deserves it: the user is then told nothing, and the graph stays as it is."

// The kinds of records an attention item may be about: kind:id. It may be
// about a key too (about_key.go): project:<name>, pr:<owner>/<repo>#<n>,
// alert:<id>…, the id as written. No kind is a tool's: an item of a
// node's source is raised through its node (node_live.go).
const (
	refNode = "node" // node:<id>: the node takes the weight
	refCard = "card" // card:<id>, a card of the conversation
	refTask = "task" // task:<id>
)

// itemRef is a ref, parsed.
type itemRef struct {
	Kind string
	ID   string
}

func (r itemRef) String() string { return r.Kind + ":" + r.ID }

// errBadRef is a ref that does not parse.
type errBadRef struct{ why string }

func (e errBadRef) Error() string { return "bad ref: " + e.why }

// parseRef reads a ref: a record's or a key's kind (about_key.go), a
// colon, an id. A card's id is a number, a node's its id; a key's id is
// kept as written.
func parseRef(s string) (itemRef, error) {
	kind, id, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok || id == "" {
		return itemRef{}, errBadRef{"a ref is kind:id"}
	}
	r := itemRef{Kind: kind, ID: id}
	switch kind {
	case refCard:
		if n, err := strconv.ParseInt(id, 10, 64); err != nil || n <= 0 {
			return r, errBadRef{"a " + kind + " is a number"}
		}
	case refNode:
		if !nodefile.IDOK(id) {
			return r, errBadRef{"a node's id is lowercase letters and digits"}
		}
	case refTask:
	default:
		if isAliasKind(kind) {
			break
		}
		return r, errBadRef{"no kind " + strconv.Quote(kind)}
	}
	if len(id) > 1000 {
		return r, errBadRef{"too long"}
	}
	return r, nil
}

// validAttentionRef tells a ref of a known form (parseRef), short and on
// one line.
func validAttentionRef(ref string) bool {
	_, err := parseRef(ref)
	return err == nil && ref == strings.TrimSpace(ref) && len(ref) <= signalRefMax && !strings.ContainsAny(ref, "\r\n")
}

// decodeSignals reads a receipt's "attention": a list of blocks, or one
// block alone; refs given as one string are one ref. An entry without refs
// is about the message the receipt ends (a skill's run: its notification,
// skill_runs.go): kept with none. What does not read is dropped, with why.
func decodeSignals(raw json.RawMessage) ([]attentionSignal, []string) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		items = []json.RawMessage{raw}
	}
	var out []attentionSignal
	var dropped []string
	for _, it := range items {
		var m map[string]json.RawMessage
		if json.Unmarshal(it, &m) != nil {
			dropped = append(dropped, "an attention entry that is not an object")
			continue
		}
		var s attentionSignal
		if refs := m["refs"]; len(refs) == 0 || string(refs) == "null" {
			// none: about the message itself
		} else if json.Unmarshal(refs, &s.Refs) != nil {
			var one string
			json.Unmarshal(m["refs"], &one)
			s.Refs = []string{one}
		}
		var w float64
		if json.Unmarshal(m["weight"], &w) != nil || w != float64(int(w)) {
			w = 0 // not a whole number: out of range
		}
		s.Weight = int(w)
		json.Unmarshal(m["why"], &s.Why)
		json.Unmarshal(m["say"], &s.Say)
		out = append(out, s)
	}
	kept, bad := cleanSignals(out, true)
	return kept, append(dropped, bad...)
}

// cleanSignals keeps the signals of a good form, trimmed: refs of a known
// form, a weight from 1 to 5, a why cut to its length. A signal with no
// good ref left is kept with none when own (it is about the message that
// carries it: a bad ref never silences a weight), else dropped.
func cleanSignals(in []attentionSignal, own bool) ([]attentionSignal, []string) {
	var out []attentionSignal
	var dropped []string
	for _, s := range in {
		if s.Weight < 1 || s.Weight > 5 {
			dropped = append(dropped, fmt.Sprintf("weight %d out of 1-5 (%s)", s.Weight, strings.Join(s.Refs, ", ")))
			continue
		}
		var refs []string
		for _, r := range s.Refs {
			r = strings.TrimSpace(r)
			switch {
			case !validAttentionRef(r):
				dropped = append(dropped, fmt.Sprintf("unknown ref %q", truncate(r, 60)))
			case !slices.Contains(refs, r) && len(refs) < signalRefsMax:
				refs = append(refs, r)
			}
		}
		if len(refs) == 0 && !own {
			if len(s.Refs) == 0 {
				dropped = append(dropped, "a signal without refs")
			}
			continue
		}
		if len(out) == signalsMax {
			dropped = append(dropped, fmt.Sprintf("more than %d signals", signalsMax))
			break
		}
		out = append(out, attentionSignal{Refs: refs, Weight: s.Weight,
			Why: truncate(oneLine(s.Why), signalWhyMax), Say: truncate(oneLine(s.Say), signalSayMax)})
	}
	return out, dropped
}

// attendSignals puts what a receipt's attention block says in the queue
// (a skill's run that wrote one: the draw_attention tool is the way now), each on
// its node: a node's ref on that node, a card's or a task's on the node it
// waits or works in, anything else (and an entry about the run's message
// itself) on here, the run's node. One item a node, the heaviest. maker is
// who wrote it (a run's task:<id>): the user's rules know it by its about.
// The dropped are logged. It returns how many items entered.
func (c *core) attendSignals(signals []attentionSignal, dropped []string, maker, here, source string, tainted []string) int {
	for _, d := range dropped {
		log.Printf("attention: %s: dropped %s", source, d)
	}
	about := c.sourceAbout(maker)
	type entry struct {
		weight   int
		why, say string
	}
	byNode, order := map[string]entry{}, []string{}
	for _, s := range signals {
		nodes := []string{}
		for _, ref := range s.Refs {
			if id := c.refNode(ref); id != "" {
				nodes = append(nodes, id)
			}
		}
		if len(nodes) == 0 {
			nodes = []string{here}
		}
		for _, id := range nodes {
			if id == "" {
				continue
			}
			was, ok := byNode[id]
			if !ok {
				order = append(order, id)
			}
			if !ok || s.Weight > was.weight {
				byNode[id] = entry{s.Weight, cmpOr(s.Why, s.Say), s.Say}
			}
		}
	}
	n := 0
	for _, id := range order {
		e := byNode[id]
		if _, err := c.signal(signalIn{Node: id, Weight: e.weight, Why: e.why, Say: e.say, Source: source, About: about, Tainted: tainted}); err != nil {
			log.Printf("attention: %s: %v", source, err)
			continue
		}
		n++
	}
	return n
}

// refNode is the node a ref is about: a node's, the one a card waits in,
// the one a task works in; "" for any other.
func (c *core) refNode(ref string) string {
	r, err := parseRef(ref)
	if err != nil {
		return ""
	}
	switch r.Kind {
	case refNode:
		if c.onGraph(r.ID) {
			return r.ID
		}
	case refCard:
		id, _ := strconv.ParseInt(r.ID, 10, 64)
		if x, err := c.card(id); err == nil {
			return c.liveCardNode(x.Ref)
		}
	case refTask:
		return c.taskNode(r.ID)
	}
	return ""
}
