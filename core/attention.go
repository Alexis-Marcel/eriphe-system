package main

import (
	"database/sql"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The attention queue: the one path of what goes to the user. Whatever
// deserves their attention enters it through signal, and only there: a
// skill's run, a task, the brain (the draw_attention tool), and eriphe-core itself
// (a card that waits for the user's yes, a task the user asked for that
// ended, a question of Eriphe's). An item is about one node, where what
// it is about is written: the graph shows it there, from the moment it
// enters until the user opens the node (or answers its card); no message
// of the conversation carries it.
//
// An item has a ref (one item per object: node:<id>, card:<id>,
// task:<id>…), its node, a weight from 1 to 5 (5 interrupts, 4 needs the
// user now, 3 matters today, 2 is a glance, 1 is background), a short why,
// its source (who raised it) and its time. Items about the same ref merge
// while unseen: the highest weight, the latest why; seen, a new one starts
// afresh.
//
// What the queue decides, without a model (decideNotify, notify.go): the
// user's rules raise or lower the weight, and from weight 3 it leaves the
// graph to reach the user, by the router (route_send.go), with a link back
// to its node: 3 and 4 outside the quiet hours, 5 at any hour within a
// daily cap. An
// item that enters seen (its node open in front of the user) is not sent.
// An item is sent once at a weight: merged again at the same weight or
// lower, it is not sent again. A node is sent once at a weight until the
// user opens it: its other items light it, they do not send again.
//
// The workspace's Flux display (espace_mode.go) brings the queue's nodes to
// the user one at a time: there, opening a node answers nothing, so an item
// stays until the user answers it, says it is seen, or puts it off
// (nodeAnswered, nodePutOff).
//
// The subjects (subjects.go) lie over it: what the user is brought, in
// order. They change nothing of what an item lights or sends.
//
// The brain reads the open items in its turn (attentionBlock), and nothing
// waits on an item.

const attentionSchema = `CREATE TABLE IF NOT EXISTS attention (
	ref     TEXT PRIMARY KEY,
	node    TEXT NOT NULL DEFAULT '', -- the node it is about: the graph shows it there
	weight  INTEGER NOT NULL,
	why     TEXT NOT NULL DEFAULT '',
	say     TEXT NOT NULL DEFAULT '',
	source  TEXT NOT NULL DEFAULT '',
	time    INTEGER NOT NULL,
	tainted INTEGER NOT NULL DEFAULT 0,
	seen    INTEGER NOT NULL DEFAULT 0, -- unix: the user opened its node; 0 while it waits
	pushed  INTEGER NOT NULL DEFAULT 0, -- the weight it was sent to the user at; 0 for none
	about   TEXT NOT NULL DEFAULT '',   -- what the user's rules know it by: node:<id> or a key (about.go)
	later   INTEGER NOT NULL DEFAULT 0  -- unix: the user put its node off (Flux); 0 when they did not
);`

func init() {
	extraSchema = append(extraSchema, attentionSchema)
	schemaFixes = append(schemaFixes, attentionToNodes)
}

// attentionToNodes brings a queue made before the queue lit nodes up to
// date: what it held was delivered as messages, and stays seen. It makes the
// index on the node for every queue, old or new: the schema cannot, since an
// old queue has no node until this adds it.
func attentionToNodes(db *sql.DB) error {
	has, err := columns(db, "attention")
	if err != nil {
		return err
	}
	if !has["node"] {
		if err := attentionAddNode(db); err != nil {
			return err
		}
	}
	if err := addColumn(db, "attention", "later", `INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS attention_node ON attention (node)`)
	return err
}

func attentionAddNode(db *sql.DB) error {
	for _, col := range []struct{ name, def string }{
		{"node", `TEXT NOT NULL DEFAULT ''`}, {"seen", `INTEGER NOT NULL DEFAULT 0`}, {"pushed", `INTEGER NOT NULL DEFAULT 0`},
	} {
		if err := addColumn(db, "attention", col.name, col.def); err != nil {
			return err
		}
	}
	if _, err := db.Exec(`UPDATE attention SET seen = time,
		node = CASE WHEN ref LIKE 'node:%' THEN substr(ref, 6) WHEN about LIKE 'node:%' THEN substr(about, 6) ELSE '' END`); err != nil {
		return err
	}
	for _, col := range []string{"delivered", "due"} {
		if err := dropColumn(db, "attention", col); err != nil {
			return err
		}
	}
	return nil
}

const (
	attentionWhyMax  = 300
	attentionInBrain = 10 // the open items a brain's turn lists, the heaviest first

	weightInterrupts  = 5 // urgent: at any hour, within a daily cap
	weightBlocksATask = 4 // a card a task or a node waits on; a question of Eriphe's
	weightProposal    = 3 // what matters today: a task the user asked for, done
	weightBrief       = 2 // a glance: the graph only
)

// attentionItem is one thing that needs the user.
type attentionItem struct {
	Ref    string `json:"ref"`
	Node   string `json:"node"`
	Weight int    `json:"weight"`
	Why    string `json:"why"`
	Say    string `json:"say,omitempty"`
	Source string `json:"source"`
	// About is what the user's rules know it by; left empty, its node's.
	About  string    `json:"about,omitempty"`
	Time   time.Time `json:"time"`
	Seen   bool      `json:"seen,omitempty"`
	Pushed int       `json:"pushed,omitempty"`
	Later  time.Time `json:"-"` // the user put its node off; zero when they did not (read for the graph's rows only)
}

// signalIn is what enters the queue: signal's one argument.
type signalIn struct {
	Node   string // required: the node it is about, where it is written
	Ref    string // the object it is about: node:<id> when empty
	Weight int    // 1 to 5, as asked
	Why    string // one line, in the user's language
	Say    string // what the push says, if it goes; the why when empty
	Source string // who raised it: skill:<name>, task:<id>, brain, card…
	About  string // what the rules know it by; node:<id> when empty
	Asked  bool   // the user asked for it themselves: not counted in the cap
	// Urgent is set by eriphe-core only: the fixed message of a skill the
	// user marked urgent (skill_cards.go), sent at any hour.
	Urgent bool
	Where  string // a line to try first (where_now.go)
	// home: eriphe-core's own, for what has no node yet (a reminder given
	// at the home): sent, never on the graph.
	home bool
	// perm: a task's permission, which a channel answers with its buttons;
	// question: a question of the brain's, not told again on the channel
	// the user writes from (bot_channel.go).
	perm     *notePerm
	question bool
	words    map[string]string // what the push says, by language, when it is not the why
}

// signalOut is what the queue did with it.
type signalOut struct {
	Ref     string `json:"ref"`
	Node    string `json:"node"`
	Weight  int    `json:"weight"`
	Outcome string `json:"outcome"` // sent, graph or never
	Reason  string `json:"reason"`
	Note    int64  `json:"notification,omitempty"` // the notification it was sent as
}

// What became of a signal.
const (
	signalSent  = "sent"  // on the graph, and sent to the user
	signalGraph = "graph" // on the graph only
	signalNever = "never" // a rule of the user's says never: not even the graph
)

// signal puts an item in the queue: the one way anything reaches the
// user. Its node is lit on the graph; past its weight's threshold it is
// sent to the user too, once at a weight.
func (c *core) signal(s signalIn) (signalOut, error) {
	s.Node = strings.TrimSpace(s.Node)
	if s.Node == "" && !s.home {
		return signalOut{}, fmt.Errorf("a signal is about a node: where what it says is written")
	}
	if c.nodes != nil && s.Node != "" {
		sum, err := c.nodes.Get(s.Node)
		if err != nil {
			return signalOut{}, fmt.Errorf("no node %s", s.Node)
		}
		if !sum.Archived.IsZero() {
			return signalOut{}, fmt.Errorf("node %s is archived", s.Node)
		}
	}
	if s.Ref == "" && s.Node != "" {
		s.Ref = nodeRef(s.Node)
	}
	if s.Ref == "" {
		return signalOut{}, fmt.Errorf("a signal names what it is about")
	}
	if s.About == "" && s.Node != "" {
		s.About = nodeRef(s.Node)
	}
	why := truncate(oneLine(strings.TrimSpace(s.Why)), attentionWhyMax)
	if why == "" {
		return signalOut{}, fmt.Errorf("a signal says why")
	}
	cx, err := c.notifyContext()
	if err != nil {
		return signalOut{}, err
	}
	d := decideNotify(notifyItem{Weight: s.Weight, About: s.About, Ref: s.Ref, Asked: s.Asked, Urgent: s.Urgent}, cx)
	out := signalOut{Ref: s.Ref, Node: s.Node, Weight: d.Weight, Reason: d.Reason}
	if d.Outcome == outcomeNever {
		out.Outcome = signalNever
		c.attentionDone(s.Ref)
		return out, nil
	}
	now := time.Now()
	front, seen := c.inFrontOf(s.Node), int64(0) // in front of the user already: shown, not sent
	if front && !c.flux() {
		seen = now.Unix()
	}
	c.store.db.Exec(`INSERT INTO attention (ref, node, weight, why, say, source, time, seen, pushed, about) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?)
		ON CONFLICT (ref) DO UPDATE SET node = excluded.node,
			weight = CASE WHEN seen > 0 THEN excluded.weight ELSE MAX(weight, excluded.weight) END,
			pushed = CASE WHEN seen > 0 THEN 0 ELSE pushed END,
			seen = excluded.seen, why = excluded.why, say = excluded.say, source = excluded.source, time = excluded.time, about = excluded.about`,
		s.Ref, s.Node, d.Weight, why, truncate(oneLine(s.Say), attentionWhyMax), s.Source, now.Unix(), seen, s.About)
	if s.Node != "" {
		c.store.db.Exec(`UPDATE attention SET later = 0 WHERE node = ? AND later > 0`, s.Node) // something new: no longer put off
	}
	var weight, pushed int
	c.store.db.QueryRow(`SELECT weight, pushed FROM attention WHERE ref = ?`, s.Ref).Scan(&weight, &pushed)
	out.Weight, out.Outcome = weight, signalGraph
	if d.Outcome == outcomeNow && !front && d.Weight > pushed && !c.nodeCalled(s.Node, s.Ref, d.Weight) {
		n := &notification{Text: truncate(cmpOr(oneLine(s.Say), why), notifyTextMax), Why: why, Ref: s.Ref, About: s.About,
			Source: cmpOr(s.Source, notifyFromBrain), node: s.Node}
		if err := c.sendNote(n, d, s); err != nil {
			log.Printf("attention: %s: %v", s.Ref, err)
		} else {
			c.store.db.Exec(`UPDATE attention SET pushed = ? WHERE ref = ?`, d.Weight, s.Ref)
			out.Outcome, out.Note = signalSent, n.ID
		}
	}
	if s.Node == "" {
		c.store.db.Exec(`UPDATE attention SET seen = ? WHERE ref = ?`, now.Unix(), s.Ref) // on no node: sent or not, never on the graph
	}
	log.Printf("attention: %s on %s weight %d: %s (%s)", s.Ref, s.Node, out.Weight, out.Outcome, d.Reason)
	if weight == weightInterrupts && s.Node != "" && seen == 0 {
		c.urgentSubject(s, why) // subjects.go
	}
	if s.Node != "" && seen == 0 && !strings.HasPrefix(s.Ref, refTask+":") { // a task's end is told with its report (brain.go)
		c.arrive(arrivalAttention, s.Ref, s.Node, fmt.Sprintf("Signalé par %s, poids %d : %s", cmpOr(s.Source, "?"), weight, cmpOr(strings.TrimSpace(s.Say), why)))
	}
	c.nodeMoved(s.Node, false)
	c.bump()
	return out, nil
}

// nodeCalled tells whether the user was already sent for this node at the
// weight or above since last opening it: the node brings them back, not
// each of its items, so a batch of cards raised on one node is sent once.
func (c *core) nodeCalled(node, ref string, weight int) bool {
	if node == "" {
		return false
	}
	opened, _ := strconv.ParseInt(c.store.get(nodeOpenedKey(node)), 10, 64)
	var n int
	c.store.db.QueryRow(`SELECT COUNT(*) FROM attention WHERE node = ? AND ref != ? AND pushed >= ? AND time > ?`,
		node, ref, weight, opened).Scan(&n)
	return n > 0
}

func nodeOpenedKey(node string) string { return "node_opened:" + node }

// inFrontOf tells whether a node is open on a screen in front of the
// user now: what is signalled there is seen as it enters.
func (c *core) inFrontOf(node string) bool {
	if c.push == nil || !c.push.inFront() {
		return false
	}
	return node == "" || slices.Contains(c.view().Open, node) // the home: the user is there
}

// attentionSeen marks what waited on nodes seen: the user opened them.
// A card's item stays until its card is answered.
func (c *core) attentionSeen(nodes []string) {
	now := c.nodesOpened(nodes)
	for _, id := range nodes {
		res, err := c.store.db.Exec(`UPDATE attention SET seen = ? WHERE node = ? AND seen = 0 AND ref NOT LIKE 'card:%'`, now, id)
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n > 0 {
			c.nodeMoved(id, false)
		}
	}
}

// nodesOpened notes when the user last opened nodes (nodeCalled): now.
func (c *core) nodesOpened(nodes []string) int64 {
	now := time.Now().Unix()
	for _, id := range nodes {
		c.store.set(nodeOpenedKey(id), strconv.FormatInt(now, 10))
	}
	return now
}

// nodeAnswered is the user done with what a node brought them in Flux: they
// answered it, wrote about it or said it is seen. What has an answer of its
// own (a card, a permission) waits for it.
func (c *core) nodeAnswered(id string) {
	res, err := c.store.db.Exec(`UPDATE attention SET seen = ? WHERE node = ? AND seen = 0 AND ref NOT LIKE 'card:%' AND ref NOT LIKE 'perm:%'`,
		time.Now().Unix(), id)
	if err != nil {
		log.Printf("attention: %s answered: %v", id, err)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		c.nodeMoved(id, false)
	}
}

// nodePutOff puts what waits on a node after everything else that waits,
// until something new comes on it.
func (c *core) nodePutOff(id string) {
	res, err := c.store.db.Exec(`UPDATE attention SET later = ? WHERE node = ? AND (seen = 0 OR ref LIKE 'card:%')`, time.Now().Unix(), id)
	if err != nil {
		log.Printf("attention: %s put off: %v", id, err)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		c.nodeMoved(id, false)
	}
}

// attentionDone takes an item out: the user answered it, or it is gone.
func (c *core) attentionDone(ref string) {
	var node string
	c.store.db.QueryRow(`SELECT node FROM attention WHERE ref = ?`, ref).Scan(&node)
	c.store.db.Exec(`DELETE FROM attention WHERE ref = ?`, ref)
	c.nodeMoved(node, false)
}

func cardItemRef(id int64) string { return "card:" + strconv.FormatInt(id, 10) }

// cardWeight is a card's weight by its kind: what a task or a node waits
// on needs the user now; what the user asked to be done (a skill, a
// monitor, a run's calls) matters today; a reminder to keep, and the small
// things (a rule, a setting), are a glance.
func cardWeight(kind string) int {
	switch {
	case blocksATask(kind):
		return weightBlocksATask
	case kind == cardIntention:
		return weightBrief
	case kind == cardRule || kind == cardSetting:
		return 1
	}
	return weightProposal
}

// attendCard puts a waiting card in the queue, on the node it waits in:
// the node shows it until the card is answered. A card in no node is not
// on the graph: out of the brain's turn, one that weighs 4 (a task waits
// on it) is shown at once under a message of its own, which a channel the
// user writes from relays with its buttons (channelCards); a lighter one
// waits in « À valider ».
func (c *core) attendCard(x convoCard, p proposal, source string) {
	if x.State != cardPending {
		return
	}
	node := c.liveCardNode(x.Ref)
	if node == "" {
		if id, ok := strings.CutPrefix(x.About, refNode+":"); ok && c.onGraph(id) {
			node = id
		}
	}
	text := p.Text(c.userLang())
	if text == "" {
		text = x.Text
	}
	why := tr(c.userLang(), "card.kind."+x.Kind) + " : " + text
	weight := cardWeight(x.Kind)
	if x.Kind == cardCalls && slices.ContainsFunc(c.batchAsks(p.ID), c.brainKept) {
		weight = weightBlocksATask // asked by the brain in its turn: what the user is talking about, as an access was
	}
	if node == "" {
		var told int // once: this card is attended to again as it moves
		c.store.db.QueryRow(`SELECT COUNT(*) FROM arrivals WHERE ref = ?`, cardItemRef(x.ID)).Scan(&told)
		if told == 0 {
			c.arrive(arrivalAttention, cardItemRef(x.ID), "", fmt.Sprintf("Attend son oui, poids %d : %s", weight, why))
		}
		if !x.Turn && weight >= weightBlocksATask { // a turn's card goes with its message (attachTurnCards)
			c.cardAlone(x, why)
		}
		return
	}
	if _, err := c.signal(signalIn{Node: node, Ref: cardItemRef(x.ID), Weight: weight, Why: why,
		Source: cmpOr(source, "card"), About: x.About, Asked: true}); err != nil {
		log.Printf("attention: card %d: %v", x.ID, err)
	}
}

// cardAlone shows a card in no node under a message of its own, written
// as the brain's, not asked again as a question (pushWaiting).
func (c *core) cardAlone(x convoCard, why string) {
	if x.Seq > 0 {
		return
	}
	seq, err := c.store.addMessage(roleBrain, why, true)
	if err != nil {
		log.Printf("attention: card %d: %v", x.ID, err)
		return
	}
	c.store.set(notifiedKey(int(seq)), "1")
	c.store.db.Exec(`UPDATE convo_cards SET seq = ?, turn = 0, attached = ? WHERE id = ? AND seq = 0`, seq, time.Now().Unix(), x.ID)
	c.bump()
}

// attentionOpen is what still waits for the user, the heaviest and latest
// first.
func (c *core) attentionOpen() []attentionItem {
	return c.attentionWhere(`(seen = 0 OR ref LIKE 'card:%') ORDER BY weight DESC, time DESC`)
}

// attentionWhere reads the items. A card's item whose card no longer
// waits (decided on a page, in words, or gone) leaves the queue here.
func (c *core) attentionWhere(where string, args ...any) []attentionItem {
	rows, err := c.store.db.Query(`SELECT ref, node, weight, why, say, source, about, time, seen, pushed
		FROM attention WHERE `+where, args...)
	if err != nil {
		return nil
	}
	var items []attentionItem
	for rows.Next() {
		var it attentionItem
		var at, seen int64
		if rows.Scan(&it.Ref, &it.Node, &it.Weight, &it.Why, &it.Say, &it.Source, &it.About, &at, &seen, &it.Pushed) == nil {
			it.Time, it.Seen = time.Unix(at, 0), seen > 0
			items = append(items, it)
		}
	}
	rows.Close()
	out := []attentionItem{}
	for _, it := range items {
		if raw, ok := strings.CutPrefix(it.Ref, "card:"); ok {
			id, _ := strconv.ParseInt(raw, 10, 64)
			x, err := c.card(id)
			if err != nil {
				c.attentionDone(it.Ref)
				continue
			}
			if x, _ = c.liveCard(x); x.State != cardPending {
				c.attentionDone(it.Ref)
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

// nodeAttention is what waits for the user on each node, by node: its
// heaviest open item (the graph lights the node by it).
func (c *core) nodeAttention() map[string]attentionItem {
	out := map[string]attentionItem{}
	for _, it := range c.attentionOpen() {
		if it.Node == "" {
			continue
		}
		if was, ok := out[it.Node]; !ok || it.Weight > was.Weight {
			out[it.Node] = it
		}
	}
	return out
}

// attentionBlock lists the open items for the brain's turn: what waits for
// the user on the graph; "" when nothing does.
func (c *core) attentionBlock() string {
	items := c.attentionOpen()
	if len(items) == 0 {
		return ""
	}
	var lines []string
	for i, it := range items {
		if i == attentionInBrain {
			lines = append(lines, fmt.Sprintf("- … et %d autre(s)", len(items)-i))
			break
		}
		line := fmt.Sprintf("- %s, nœud %s (poids %d, %s) : %s", it.Ref, it.Node, it.Weight, it.Source, packQuote(it.Why))
		if it.Pushed > 0 {
			line += " (prévenu)"
		}
		lines = append(lines, line)
	}
	return fmt.Sprintf("[en attente de %s, allumé sur son graphe jusqu'à ce qu'il ouvre le nœud : ne le recopie pas, réfère-t'y s'il en parle :\n%s]",
		c.conf().User, strings.Join(lines, "\n"))
}

// A proposal waiting without being in the queue (made before the queue
// lit nodes, or raised while eriphe-core stopped) enters it at start.

const cardsAttendedEachMax = 50

// attendQueuedCards puts the waiting cards not in the queue in it.
func (c *core) attendQueuedCards() {
	waiting, err := c.cardsWhere(`state = ? ORDER BY id LIMIT ?`, cardPending, cardsAttendedEachMax)
	if err != nil {
		return
	}
	for _, x := range waiting {
		var in int
		if c.store.db.QueryRow(`SELECT COUNT(*) FROM attention WHERE ref = ?`, cardItemRef(x.ID)).Scan(&in); in > 0 {
			continue // there already
		}
		x, p := c.liveCard(x)
		c.attendCard(x, p, "")
	}
}
