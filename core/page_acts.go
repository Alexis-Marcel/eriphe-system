package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// An action the page places (docs/node-format.md, « Actions »): a link
// [Jeter ces mails](do:mail/trash) alone on the first line under a
// heading acts on the items the page references from that heading to the
// next of its level or higher (nodefile's Scope); the same link on an
// item's line, after its reference, acts on the items of that line only,
// a button on its row. The page says where the action is; code composes
// it. Nothing here knows a server or a tool.
//
//   - Its items: the references in its scope to the tool's server's
//     items (page_items.go), each id once, on a row the reader sees (not
//     a paragraph's, nor a folded callout's), but those whose item is
//     ticked (done or dropped), and those a call of the same tool already
//     names in the node (waiting on its own card, or said yes to lately,
//     ran or running): the same yes is not asked twice.
//   - Its words are code's: what the tool does to how many (the card's
//     sentence, call_words.go), each item as its server reads it (a free
//     read, as a card on an item), each fixed argument by its name and
//     value as the tool declares them (actArgWords), never the link's
//     words; a reference whose words do not say the item read is marked
//     misleading.
//   - Its calls are composed from the tool's input schema: its fixed
//     arguments, written after ? (do:mail/move?to=archive), each one the
//     schema declares, of its type, never the items' ids (fixedInput);
//     and the argument that takes the items' ids (actArg): one call with
//     them all when it takes a list, one call each when it takes one id.
//     A tool whose every required argument is fixed and that takes no
//     ids acts on no item: one call of its fixed arguments (bare). A tool
//     that requires anything else has no do: (nothing is made up).
//   - The account: a tool that takes an account (its schema's account)
//     the link does not fix is called once per account of its items, each
//     as its server's read of the item says it (the read tool's declared
//     account, item_open.go): the grid then judges each call by its
//     account. An item whose account could not be read is never guessed:
//     where the accounts' grids differ, it is left out, as is one of an
//     account the grid never allows; none left, the action acts on nothing.
//     A link that fixes account= acts on the items of that account only.
//   - The author of its line must have the tool (the page check says it
//     at the write, do-tool): who wrote the line, by the node's versions
//     (lineAuthor), as the write's check knew them; an item's line is
//     known without its box, so that a tick never makes it the user's.
//   - It is not kept while it waits: the page is its state. Its card is
//     drawn from the page as it is, the user unticks what stays, and at
//     the yes code reads the page again: only the items ticked that are
//     still in its scope run, never one added since the card was drawn.
//     Then the calls are kept as one calls card on the node and that card
//     is said yes to at once, by this yes: the run, its outcome (the orb's
//     « C'est fait »), its record (« Déjà décidé ») and the skill woken to
//     write the page again are the card's, as for any other
//     (item_cards.go). Every call goes through the access grid
//     (catalogCall): one the grid never allows is refused before, and
//     fails if it changed since.

// A do:'s yes keeps its calls with the do: they came from (access_asks's
// act: actKey), so that its line, not the foot of the page, shows its
// card while it runs and once it ran (actCard, actPlaced).
func init() {
	schemaFixes = append(schemaFixes, func(db *sql.DB) error {
		return addColumn(db, "access_asks", "act", "TEXT NOT NULL DEFAULT ''")
	})
}

// Why a do: acts on nothing, as the page says it (its words in actWhy).
const (
	actPlace   = "place"   // not alone on its line under a heading, nor on an item's line
	actTool    = "tool"    // no such tool in the catalog
	actAuthor  = "author"  // the author of its line does not have the tool
	actArgs    = "args"    // a fixed argument the tool does not take so
	actCompose = "compose" // the tool requires an argument neither fixed nor the ids
	actGrid    = "grid"    // the access grid never allows it
	actAccount = "account" // its accounts differ in the grid, and an item's could not be read
)

// errActRefused is a yes on a do: that acts on nothing; errActNone, one
// on items none of which is still in its scope.
var (
	errActRefused = errors.New("this action cannot run")
	errActNone    = errors.New("none of the items chosen is still under its heading")
	errNotAct     = errors.New("the line is not an action on its heading's items")
)

// pageAct is a do: of a node's page as code composes it: what the page
// draws on its line, and what its yes runs.
type pageAct struct {
	Line int    `json:"line"`
	N    int    `json:"n,omitempty"` // which do: of its line, from 0
	Text string `json:"text"`        // the line as stored: the yes names it
	Tool string `json:"tool"`        // server/tool, as the link writes it
	// Item is the line of the item it acts on alone (a do: on its line);
	// 0 for a heading's.
	Item int `json:"item,omitempty"`
	// Bare: its tool takes no item; its yes makes one call of its fixed
	// arguments.
	Bare    bool   `json:"bare,omitempty"`
	Refused string `json:"refused,omitempty"`
	Why     string `json:"why,omitempty"` // refused, in words
	// Args are its fixed arguments in code's words.
	Args []actArgWords `json:"args,omitempty"`
	// Items are what it acts on now, in the page's order.
	Items []actItem `json:"items"`
	// Acts: what Oui does for 1, 2… of its items ticked (one, for a bare
	// one that still has its call to make); Verbs: what its button says.
	Acts  []string `json:"acts,omitempty"`
	Verbs []string `json:"verbs,omitempty"`
	// Tainted: the page is someone else's words (the node is external).
	Tainted bool `json:"tainted,omitempty"`
	// Card is the card its last yes made, within itemCardsKept: its line
	// shows it, the foot of the page does not.
	Card string `json:"card,omitempty"`

	key       string         // the do: as its calls keep it (actKey)
	name      string         // its call's name (mcp__server__tool)
	arg       string         // the argument of its ids
	list      bool           // a list of them: one call
	fixed     map[string]any // its fixed arguments, as the schema types them
	byAccount bool           // one call per account of its items
	taint     string
}

// actArgWords is a fixed argument as a do:'s card says it: its name and
// its value as the tool declares them, the value as written beside when
// those words say it otherwise (shortened, named).
type actArgWords struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Raw   string `json:"raw,omitempty"`
}

// actItem is an item a do: acts on: its reference (label, line), the row
// that carries its box, its id, and the item as its server read it.
type actItem struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Line       int    `json:"line"`
	Row        int    `json:"row"`
	Title      string `json:"title,omitempty"`
	Detail     string `json:"detail,omitempty"`
	External   bool   `json:"external,omitempty"`
	Misleading bool   `json:"misleading,omitempty"`
	Unread     bool   `json:"unread,omitempty"`
	account    string // as its server's read says it
}

// actCall is one call of a do: on items, in their account ("" for none
// named).
type actCall struct {
	items   []actItem
	account string
}

// composeAct is the n-th do: (from 0) on the line ref names of node id's
// last version: its items (read by their server when read is set, for
// its words, and always when it takes their account) and its calls'
// shape. An error when the line is gone, or holds no such do:.
func (c *core) composeAct(ctx context.Context, id string, ref nodefile.LineRef, n int, read bool, lang string) (pageAct, error) {
	d, err := c.nodes.Read(id, 0)
	if err != nil {
		return pageAct{}, errNoNode
	}
	body, err := d.Node.Body()
	if err != nil {
		return pageAct{}, errNotAct
	}
	ln, err := nodefile.FindLine(body, ref)
	if err != nil {
		return pageAct{}, err
	}
	p := nodefile.ReadPage(body)
	var l nodefile.PageLink
	k := -1
	for _, x := range p.Links {
		if x.Kind == nodefile.LinkDo && x.Line == ln {
			if k++; k == n {
				l = x
				break
			}
		}
	}
	if n < 0 || k != n {
		return pageAct{}, errNotAct
	}
	lines := strings.Split(body, "\n")
	tool, args, argsOK := nodefile.ParseDo(l.Target)
	a := pageAct{Line: ln, N: n, Text: strings.TrimRight(lines[ln-1], "\r"), Tool: tool, Items: []actItem{}, Tainted: d.Node.Meta.External}
	if a.Tainted {
		a.taint = "page " + nodeRef(id)
	}
	refuse := func(why string) (pageAct, error) {
		a.Refused, a.Why, a.Items, a.Acts, a.Verbs = why, tr(lang, "act.do."+why), []actItem{}, nil, nil
		return a, nil
	}
	sec, ok := p.Scope(l)
	if !ok {
		return refuse(actPlace)
	}
	a.Item = sec.Item
	a.key = actKey(p, l, lines)
	a.Card = c.actCard(id, a.key)
	server, name, _ := strings.Cut(tool, "/")
	a.name = claudeToolName(server, name)
	schema := c.inputSchema(a.name)
	if server == "" || name == "" || schema == nil {
		return refuse(actTool)
	}
	if !c.authorHasTool(c.doAuthor(id, doSig(p, l, lines)), tool) {
		return refuse(actAuthor)
	}
	if !argsOK {
		return refuse(actArgs)
	}
	if a.fixed, ok = fixedInput(schema, args); !ok {
		return refuse(actArgs)
	}
	if a.arg, a.list, a.Bare, ok = actArg(schema, a.fixed); !ok {
		return refuse(actCompose)
	}
	a.Args = c.actArgWords(a.name, schema, args, a.fixed, lang)
	props, _ := schema["properties"].(map[string]any)
	_, takesAccount := props["account"]
	fixedAccount, _ := a.fixed["account"].(string)
	a.byAccount = takesAccount && fixedAccount == "" && !a.Bare
	// The tool as the grid says it, before its items: one it never allows
	// on any account.
	if f := c.pool.facts(a.name, a.input(actCall{})); !f.noAccount && f.value == gridNever && !f.gesture {
		return refuse(actGrid)
	}
	if a.Bare {
		input := a.input(actCall{})
		if f := c.pool.facts(a.name, input); f.noAccount {
			a, err := refuse(actAccount)
			a.Why = tr(lang, "act.account") // it must fix its account
			return a, err
		}
		if raw, _ := json.Marshal(input); !c.actedOn(id, a.name).inputs[string(raw)] {
			q := a.question(nil)
			a.Acts, a.Verbs = []string{c.kindSentence(q, 0, lang)}, []string{c.callVerb(q, 1, lang)}
		}
		return a, nil
	}
	a.Items = c.actItems(id, p, sec, server, a.name)
	if (read || a.byAccount || fixedAccount != "") && len(a.Items) > 0 {
		ls := make([]itemLabel, len(a.Items))
		for i, it := range a.Items {
			ls[i] = itemLabel{ID: it.ID, Server: server}
		}
		c.itemWords(ctx, server, ls)
		for i := range a.Items {
			it := &a.Items[i]
			it.Title, it.Detail, it.External = ls[i].Title, ls[i].Detail, !c.trustsServer(server)
			it.Unread = it.Title == "" && it.Detail == ""
			it.Misleading = pageMisleads(p, it.Label, ls[i])
			it.account = ls[i].Account
		}
	}
	if fixedAccount != "" {
		// An item of another account is not this link's.
		a.Items = slices.DeleteFunc(a.Items, func(it actItem) bool {
			return it.account != "" && !strings.EqualFold(it.account, fixedAccount)
		})
	}
	// Each call as the grid says it: the items of one it refuses (an
	// account it never allows, or one not read where the accounts differ)
	// are left out; the action acts on nothing when none is left.
	why, kept := "", map[string]bool{}
	for _, call := range a.calls(a.Items) {
		switch f := c.pool.facts(a.name, a.input(call)); {
		case f.noAccount:
			why = actAccount
		case f.value == gridNever && !f.gesture:
			why = actGrid
		default:
			for _, it := range call.items {
				kept[it.ID] = true
			}
		}
	}
	a.Items = slices.DeleteFunc(a.Items, func(it actItem) bool { return !kept[it.ID] })
	if len(a.Items) == 0 && why != "" {
		return refuse(why)
	}
	if count := len(a.Items); count > 0 {
		q := a.question(a.Items)
		for k := 1; k <= count; k++ {
			a.Acts = append(a.Acts, c.kindSentence(q, k, lang))
			a.Verbs = append(a.Verbs, c.callVerb(q, k, lang))
		}
	}
	return a, nil
}

// actItems are the items a do: acts on now (see the top of this file).
func (c *core) actItems(node string, p *nodefile.Page, sec nodefile.Section, server, name string) []actItem {
	refs := map[string]refItem{}
	for _, r := range c.refItems(p) {
		if r.Server == server {
			refs[r.Label] = r
		}
	}
	done := c.actedOn(node, name).items
	out := []actItem{}
	for _, u := range sec.Uses {
		r, ok := refs[u.Label]
		if !ok || u.Task == nodefile.TaskDone || u.Task == nodefile.TaskDropped || done[r.ID] {
			continue
		}
		row := p.Row(u.Item)
		if row == 0 || p.Unseen(u.Line) || slices.ContainsFunc(out, func(x actItem) bool { return x.ID == r.ID }) {
			continue
		}
		out = append(out, actItem{ID: r.ID, Label: r.Label, Line: u.Line, Row: row})
	}
	return out
}

// acted is what calls of a tool already do in a node: the items they
// name, and their inputs (as stored).
type acted struct {
	items  map[string]bool
	inputs map[string]bool
}

// actedOn is what calls of tool name already do in a node: one that
// waits on its card, or one said yes to within itemCardsKept that did not
// fail.
func (c *core) actedOn(node, name string) acted {
	out := acted{items: map[string]bool{}, inputs: map[string]bool{}}
	asks := c.asksWhere(`node = ? AND batch != 0 AND call LIKE ? AND (state = ? OR state = ? AND decided >= ?)`,
		node, name+" %", startProposed, startApproved, time.Now().Add(-itemCardsKept).Unix())
	for _, x := range asks {
		if n, _, _ := strings.Cut(x.Call, " "); n != name {
			continue
		}
		if x.State == startProposed && !c.askWaits(x) {
			continue
		}
		if s, _ := c.callState(x.ID); x.State == startApproved && s == callFailed {
			continue
		}
		for _, id := range choiceItems(x) {
			out.items[id] = true
		}
		out.inputs[x.Input] = true
	}
	return out
}

// actArg is the argument of a tool's input that takes the items' ids, as
// its schema says it, its fixed arguments aside: the one it requires
// (the account aside: code names it), else (none required) the one named
// for ids (idArg); list when it takes a list of strings, else one string.
// bare when it requires nothing else and has no argument named for ids:
// it takes no item. ok is false when it requires more than one argument
// not fixed, or the one takes no ids.
func actArg(schema map[string]any, fixed map[string]any) (arg string, list, bare, ok bool) {
	props, _ := schema["properties"].(map[string]any)
	var cands []string
	accountLeft := false
	if req, _ := schema["required"].([]any); len(req) > 0 {
		for _, r := range req {
			s, ok := r.(string)
			if _, isFixed := fixed[s]; !ok || isFixed {
				continue
			}
			if s == "account" {
				accountLeft = true
				continue
			}
			cands = append(cands, s)
		}
	}
	if len(cands) == 0 {
		for k := range props {
			if _, isFixed := fixed[k]; !isFixed && idArg(k, nil, nil) {
				cands = append(cands, k)
			}
		}
		if len(cands) == 0 {
			return "", false, !accountLeft, !accountLeft
		}
	}
	if len(cands) != 1 {
		return "", false, false, false
	}
	p, _ := props[cands[0]].(map[string]any)
	switch {
	case schemaIs(p, "array"):
		items, _ := p["items"].(map[string]any)
		if !schemaIs(items, "string") {
			return "", false, false, false
		}
		return cands[0], true, false, true
	case schemaIs(p, "string"):
		return cands[0], false, false, true
	}
	return "", false, false, false
}

// fixedInput is a do:'s fixed arguments as its tool's input takes them:
// each a property its schema declares, never the items' ids (the items
// are the page's references, read): neither one named for ids nor the one
// the tool takes them by when nothing is fixed (actArg); its value of the
// property's type (a string, an integer, a number, true or false; one of
// its enum when it has one). ok is false otherwise: nothing is made to
// fit.
func fixedInput(schema map[string]any, args []nodefile.DoArg) (map[string]any, bool) {
	props, _ := schema["properties"].(map[string]any)
	ids, _, _, _ := actArg(schema, nil)
	out := map[string]any{}
	for _, x := range args {
		p, known := props[x.Name].(map[string]any)
		if !known || idArg(x.Name, nil, nil) || x.Name == ids {
			return nil, false
		}
		var v any
		var err error
		switch {
		case schemaIs(p, "string"):
			v = x.Value
		case schemaIs(p, "integer"):
			v, err = strconv.ParseInt(x.Value, 10, 64)
		case schemaIs(p, "number"):
			v, err = strconv.ParseFloat(x.Value, 64)
		case schemaIs(p, "boolean"):
			v, err = strconv.ParseBool(x.Value)
			if x.Value != "true" && x.Value != "false" {
				err = strconv.ErrSyntax
			}
		default:
			return nil, false
		}
		if err != nil {
			return nil, false
		}
		if enum, _ := p["enum"].([]any); len(enum) > 0 && !slices.ContainsFunc(enum, func(e any) bool { return valueText(e) == valueText(v) }) {
			return nil, false
		}
		out[x.Name] = v
	}
	return out, true
}

// doArgsWrong is what is wrong with a do: link's fixed arguments for its
// tool, in code's words, for the page check (nodefile's Check): "" when
// nothing is, or when the tool is not in the catalog (do-tool says it).
// Its words never repeat the page's.
func (c *core) doArgsWrong(tool string, args []nodefile.DoArg) string {
	server, name, _ := strings.Cut(tool, "/")
	schema := c.inputSchema(claudeToolName(server, name))
	if schema == nil {
		return ""
	}
	fixed, ok := fixedInput(schema, args)
	if !ok {
		return "a fixed argument this tool does not take so: each must be one its input declares, never the items' ids (they are the references the do: acts on), its value of its type (text, a number, true or false, or one of the values it lists)"
	}
	if _, _, _, ok := actArg(schema, fixed); !ok {
		return "this tool requires an argument that is neither fixed after ? nor the items' ids: fix it after ? (do:server/tool?name=value)"
	}
	return ""
}

// actArgWords are a do:'s fixed arguments in code's words, in the order
// written: each named as its tool names it (its declared words, else its
// schema's title, else the user's words for a common name, else its own),
// its value by the tool's declared words, the value as written beside
// when they differ. The account is one of them when the link fixes it.
func (c *core) actArgWords(name string, schema map[string]any, args []nodefile.DoArg, fixed map[string]any, lang string) []actArgWords {
	props, _ := schema["properties"].(map[string]any)
	says := c.toolSaysOf(name)
	var out []actArgWords
	for _, x := range args {
		v := fixed[x.Name]
		full := argValue(v, lang)
		w := ""
		if says != nil {
			w = says.argWords(x.Name, v, lang, c.userZone())
		}
		if w == "" {
			w = full
		}
		n := ""
		if says != nil {
			n = says.argName(x.Name, lang)
		}
		if n == "" {
			n = paramName(x.Name, props, lang)
		}
		a := actArgWords{Name: n, Value: w}
		if w != full {
			a.Raw = full
		}
		out = append(out, a)
	}
	return out
}

// schemaIs tells whether a schema's type is t (or a list holding t, its
// other types null).
func schemaIs(s map[string]any, t string) bool {
	switch x := s["type"].(type) {
	case string:
		return x == t
	case []any:
		has := false
		for _, e := range x {
			switch e {
			case t:
				has = true
			case "null":
			default:
				return false
			}
		}
		return has
	}
	return false
}

// input is the input of one call: its fixed arguments, the account its
// items are of when the tool takes it, and their ids (all of them for a
// list; the first, else). A bare do: has its fixed arguments alone.
func (a pageAct) input(call actCall) map[string]any {
	in := maps.Clone(a.fixed)
	if in == nil {
		in = map[string]any{}
	}
	if a.Bare {
		return in
	}
	if a.byAccount && call.account != "" {
		in["account"] = call.account
	}
	if !a.list {
		id := ""
		if len(call.items) > 0 {
			id = call.items[0].ID
		}
		in[a.arg] = id
		return in
	}
	ids := []any{}
	for _, it := range call.items {
		ids = append(ids, it.ID)
	}
	in[a.arg] = ids
	return in
}

// calls are a do:'s calls on items: per account of theirs when it takes
// it (in the order of the page), one for them all, or one each; one call
// of its fixed arguments for a bare one.
func (a pageAct) calls(items []actItem) []actCall {
	if a.Bare {
		return []actCall{{}}
	}
	var groups []actCall
	for _, it := range items {
		acct := ""
		if a.byAccount {
			acct = it.account
		}
		i := slices.IndexFunc(groups, func(g actCall) bool { return g.account == acct })
		if i < 0 {
			groups = append(groups, actCall{account: acct})
			i = len(groups) - 1
		}
		groups[i].items = append(groups[i].items, it)
	}
	if a.list {
		return groups
	}
	var out []actCall
	for _, g := range groups {
		for _, it := range g.items {
			out = append(out, actCall{items: []actItem{it}, account: g.account})
		}
	}
	return out
}

// question is a call of the do: on items, as a card says it (by count:
// labels with their ids only).
func (a pageAct) question(items []actItem) accessQuestion {
	raw, _ := json.Marshal(a.input(actCall{items: items}))
	q := accessQuestion{Call: a.name + " []", Input: string(raw)}
	for _, it := range items {
		q.Labels = append(q.Labels, itemLabel{ID: it.ID})
	}
	return q
}

// doSig is a do: as its author is known by: the text of its heading (""
// for an item's line under none) and its line, without what a tick
// changes (nodefile's LineText). The same line under another heading, or
// in code, is another.
func doSig(p *nodefile.Page, l nodefile.PageLink, lines []string) string {
	heading, line := "", ""
	if h := p.Heading(l.Heading); h != nil {
		heading = h.Text
	}
	if l.Line >= 1 && l.Line <= len(lines) {
		line = lines[l.Line-1]
	}
	return strings.TrimSpace(heading) + "\x00" + nodefile.LineText(line)
}

// actKey is a do: as the calls of its yes keep it: its line (doSig) and
// its target, which tells it from another do: of the same line.
func actKey(p *nodefile.Page, l nodefile.PageLink, lines []string) string {
	return doSig(p, l, lines) + "\x00" + l.Target
}

// actCard is the calls card the last yes on the do: key of node id made,
// kept within itemCardsKept; "" for none.
func (c *core) actCard(id, key string) string {
	var batch int64
	err := c.store.db.QueryRow(`SELECT batch FROM access_asks WHERE node = ? AND act = ? AND batch != 0 AND created >= ? ORDER BY id DESC LIMIT 1`,
		id, key, time.Now().Add(-itemCardsKept).Unix()).Scan(&batch)
	if err != nil || batch == 0 {
		return ""
	}
	return proposalRef(cardCalls, batch)
}

// actPlaced are the cards the do: lines of node id's page show (actCard):
// their place is there, never the foot of the page.
func (c *core) actPlaced(id string, p *nodefile.Page, body string) []string {
	lines := strings.Split(body, "\n")
	var out []string
	for _, l := range p.Links {
		if _, ok := p.Scope(l); !ok {
			continue
		}
		if ref := c.actCard(id, actKey(p, l, lines)); ref != "" && !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out
}

// doSigs are the do: links of a body placed to act (Scope), by doSig.
func doSigs(body string) map[string]bool {
	p := nodefile.ReadPage(body)
	lines := strings.Split(body, "\n")
	out := map[string]bool{}
	for _, l := range p.Links {
		if _, ok := p.Scope(l); ok {
			out[doSig(p, l, lines)] = true
		}
	}
	return out
}

// actWriter is who wrote a line of a node (a do:, a card:), known
// through a version: the versions up to through hold it, since author's.
type actWriter struct {
	author  string
	through int
}

// lineAuthor is who wrote the line sig of node id's page, as in reports
// whether a body holds it (a do: under its heading, doSigs; a card: line,
// cardLineIn): the author of the oldest of the versions, back from the
// last, that all hold it; "" when the last does not. Known once, it is
// checked again only in the versions written since.
func (c *core) lineAuthor(id, sig string, in func(body string) bool) string {
	vs, err := c.nodes.Versions(id)
	if err != nil || len(vs) == 0 {
		return ""
	}
	holds := func(n int) bool {
		d, err := c.nodes.Read(id, n)
		if err != nil {
			return false
		}
		body, err := d.Node.Body()
		return err == nil && in(body)
	}
	key := id + "\x00" + sig
	last := vs[len(vs)-1].N
	if m, ok := c.actAuthors.Load(key); ok {
		known := m.(actWriter)
		if known.through == last {
			return known.author
		}
		still := known.through < last
		for n := known.through + 1; still && n <= last; n++ {
			still = holds(n)
		}
		if still {
			c.actAuthors.Store(key, actWriter{known.author, last})
			return known.author
		}
	}
	author := ""
	for i := len(vs) - 1; i >= 0 && holds(vs[i].N); i-- {
		author = vs[i].Author
	}
	if author != "" {
		c.actAuthors.Store(key, actWriter{author, last})
	}
	return author
}

// doAuthor is who wrote the do: sig of node id's page (lineAuthor).
func (c *core) doAuthor(id, sig string) string {
	return c.lineAuthor(id, sig, func(body string) bool { return doSigs(body)[sig] })
}

// authorHasTool tells whether a node's author has a tool (server/tool):
// the user, in the workspace or in the files (outside), has every tool;
// the brain, those of the catalog; a task, those its grant lends; a
// skill, those its last run was lent. Code (a value, a conversion) has
// none: it writes no action.
func (c *core) authorHasTool(author, tool string) bool {
	switch {
	case author == byUser || author == nodestore.Outside:
		server, name, _ := strings.Cut(tool, "/")
		_, ok := c.conf().Servers[server]
		return ok && name != ""
	case author == byBrain:
		return c.brainHasTool(tool)
	}
	task := ""
	if t, ok := strings.CutPrefix(author, "task:"); ok {
		task = t
	} else if s, ok := strings.CutPrefix(author, "skill:"); ok {
		c.store.db.QueryRow(`SELECT task FROM skill_runs WHERE skill = ? AND task != '' ORDER BY id DESC LIMIT 1`, s).Scan(&task)
	}
	if task == "" {
		return false
	}
	t, err := c.store.task(task)
	if err != nil {
		return false
	}
	return c.lentTool(c.taskGrant(t))(tool)
}

// actYes is the user's yes on the n-th do: of a line of node id's page,
// on the items chosen (their ids, as its card drew them ticked): the do:
// composed again from the page as it is now, it runs on those of them it
// still acts on (a bare one, its one call when it is still to make),
// kept as one calls card said yes to at once. It gives the card's ref.
func (c *core) actYes(ctx context.Context, id string, ref nodefile.LineRef, n int, chosen []string, by string) (string, error) {
	c.actMu.Lock() // two yeses never run the same items
	defer c.actMu.Unlock()
	lang := c.userLang()
	a, err := c.composeAct(ctx, id, ref, n, true, lang)
	if err != nil {
		return "", err
	}
	if a.Refused != "" {
		return "", fmt.Errorf("%w: %s", errActRefused, a.Why)
	}
	var items []actItem
	for _, it := range a.Items {
		if slices.Contains(chosen, it.ID) {
			items = append(items, it)
		}
	}
	if len(items) == 0 && (!a.Bare || len(a.Acts) == 0) {
		return "", errActNone
	}
	server, _, _ := splitToolName(a.name)
	var batch int64
	var ids []int64
	for _, call := range a.calls(items) {
		group := call.items
		input := a.input(call)
		raw, _ := json.Marshal(input)
		cctx, cancel := context.WithTimeout(ctx, cardReadTimeout)
		fields, _ := json.Marshal(cardFields(c.callContext(cctx, a.name, input), input))
		cancel()
		n := c.callNeed(a.name, input, c.pool.facts(a.name, input))
		var ls []itemLabel
		for _, it := range group {
			ls = append(ls, itemLabel{ID: it.ID, Server: server, Title: it.Title, Detail: it.Detail, External: it.External})
		}
		labels, _ := json.Marshal(ls)
		item := ""
		if len(group) == 1 {
			item = group[0].ID
		}
		res, err := c.store.db.Exec(`INSERT INTO access_asks (task_id, permission_id, server, category, account, call, input, tainted, created, node, item, labels, batch, act)
			VALUES ('', '', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, n.Server, n.Category, n.Account, a.name+" "+string(fields), string(raw),
			a.taint, time.Now().Unix(), id, item, string(labels), batch, a.key)
		aid, err := rowsID(res, err)
		if err != nil {
			return "", err
		}
		if batch == 0 {
			batch = aid
			c.store.db.Exec(`UPDATE access_asks SET batch = ? WHERE id = ?`, batch, aid)
		}
		ids = append(ids, aid)
	}
	cref := proposalRef(cardCalls, batch)
	c.syncCard(c.proposalOf(cardCalls, batch)) // its card, linked to the node
	xs, err := c.cardsWhere(`ref = ? AND state = ?`, cref, cardPending)
	if err != nil || len(xs) == 0 {
		return "", errNoCard
	}
	if _, err := c.decideCardChosen(ctx, xs[0].ID, ids, nil, by); err != nil {
		return "", err
	}
	log.Printf("page %s: do: %s on %d item(s), %d fixed argument(s), card %s", id, a.Tool, len(items), len(a.fixed), cref)
	return cref, nil
}

// actIn names a do: of a page: its line (from 1, in the body as the page
// read it), the line's text as the page read it, and which do: of the
// line it is (from 0); for a yes, the items ticked, by id.
type actIn struct {
	Line  int      `json:"line"`
	Text  string   `json:"text"`
	N     int      `json:"n,omitempty"`
	Items []string `json:"items,omitempty"`
}

func (w *web) actRoutes(mux *webMux) {
	mux.Handle("POST /api/nodes/{id}/do", w.auth(w.handleNodeAct))
	mux.Handle("POST /api/nodes/{id}/do/yes", w.auth(w.handleNodeActYes))
}

// handleNodeAct is POST /api/nodes/{id}/do: a do: of the page as code
// composes it now (pageAct), its items read by their server: what its
// card draws. 404; 409 when the line is gone, there twice, or no do:.
func (w *web) handleNodeAct(rw http.ResponseWriter, r *http.Request, _ *session) {
	sum, ok := w.gestureNode(rw, r)
	if !ok {
		return
	}
	var in actIn
	if !gestureBody(rw, r, 16<<10, &in) {
		return
	}
	a, err := w.c.composeAct(r.Context(), sum.ID, nodefile.LineRef{Line: in.Line, Text: in.Text}, in.N, true, w.lang(r))
	if err != nil {
		writeActErr(rw, err, w.lang(r))
		return
	}
	writeJSON(rw, http.StatusOK, a)
}

// handleNodeActYes is POST /api/nodes/{id}/do/yes: the user's yes on a
// do:, on the items ticked (actYes). 200 with the card it made (card);
// 403 when the do: acts on nothing (refused, why in error); 409 when its
// line is gone, or none of the items is still under its heading; 410
// archived.
func (w *web) handleNodeActYes(rw http.ResponseWriter, r *http.Request, _ *session) {
	sum, ok := w.gestureNode(rw, r)
	if !ok {
		return
	}
	if !sum.Archived.IsZero() {
		writeJSON(rw, http.StatusGone, map[string]string{"error": "archived"})
		return
	}
	var in actIn
	if !gestureBody(rw, r, 64<<10, &in) {
		return
	}
	ref, err := w.c.actYes(r.Context(), sum.ID, nodefile.LineRef{Line: in.Line, Text: in.Text}, in.N, in.Items, "web")
	if err != nil {
		writeActErr(rw, err, w.lang(r))
		return
	}
	w.notify()
	writeJSON(rw, http.StatusOK, map[string]string{"card": ref})
}

// writeActErr answers a do: that could not be composed or run.
func writeActErr(rw http.ResponseWriter, err error, lang string) {
	switch {
	case errors.Is(err, errNoNode):
		writeJSON(rw, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, errActRefused):
		writeJSON(rw, http.StatusForbidden, map[string]string{"error": err.Error()})
	case errors.Is(err, errActNone):
		writeJSON(rw, http.StatusConflict, map[string]string{"error": tr(lang, "act.do.none")})
	case errors.Is(err, nodefile.ErrLineGone), errors.Is(err, nodefile.ErrLineTwice), errors.Is(err, errNotAct),
		errors.Is(err, errCardDecided), errors.Is(err, errNoCard):
		writeJSON(rw, http.StatusConflict, map[string]string{"error": err.Error()})
	default:
		writeJSON(rw, http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
}
