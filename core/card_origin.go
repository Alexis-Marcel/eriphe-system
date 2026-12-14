package main

import (
	"fmt"
	"strings"
)

// A card read alone (#551): besides what it asks, an access card and a
// task's start card say where they come from (the node, the task) and
// what their Oui does. Facts the code knows only, never words of the
// model's next to Oui and Non:
//
//   - the node is the one a calls card's calls belong to (item_cards.go):
//     the node whose item it acts on, else the node of the run that kept
//     them, never one a model names;
//   - a node's title and a task's are always shown: never
//     replaced;
//   - what Oui does follows what decideAccess or decideTaskStart do.
//
// It is read when a card is shown, not when its proposal is read.

// cardOrigin is where a card comes from and what its Oui does, in words.
type cardOrigin struct {
	Node string // the node it belongs to, "" when none
	From string // the node and the task that ask, "" when neither
	Yes  string // what Oui does, "" when the card does not say
}

// originParts are the facts a card's origin is said from.
type originParts struct {
	node  string
	title string // the node's title
	task  string // the task's title, when the card's text does not name it
}

// from says the node and the task in a line, in lang.
func (o originParts) from(lang string) string {
	var parts []string
	switch {
	case o.node != "" && o.title != "":
		parts = append(parts, fmt.Sprintf(tr(lang, "card.from.node"), shortWords(o.title)))
	case o.node != "":
		parts = append(parts, tr(lang, "card.from.noden"))
	}
	if o.task != "" {
		parts = append(parts, fmt.Sprintf(tr(lang, "card.from.task"), shortWords(o.task)))
	}
	return strings.Join(parts, " · ")
}

// shortWords is a title in a line.
func shortWords(title string) string { return truncate(oneLine(title), 80) }

// titleOfNode is a node's title, "" when there is no such node.
func (c *core) titleOfNode(id string) string {
	if c.nodes == nil {
		return ""
	}
	sum, err := c.nodes.Get(id)
	if err != nil {
		return ""
	}
	return sum.Title
}

// titleOfTask is a task's title, "" when there is no such task.
func (c *core) titleOfTask(id string) string {
	if id == "" {
		return ""
	}
	t, err := c.store.task(id)
	if err != nil {
		return ""
	}
	return t.label()
}

// accessOrigin is an access card's origin: the task when its text does
// not name it (a call of a task other than the brain's, a skill's run);
// what its Oui does.
func (c *core) accessOrigin(a accessQuestion, lang string) cardOrigin {
	var o originParts
	// A brain's call, whichever of its tasks asked (a session that started
	// fresh since has another): not a task's.
	if t, err := c.store.task(a.TaskID); a.Call != "" && !c.taskWaits(a) && (err != nil || t.Kind != assistantRoleBrain) {
		o.task = c.titleOfTask(a.TaskID) // a grant, a release or a call it waits on names its task in its text
	}
	from := o.from(lang)
	return cardOrigin{From: from, Yes: c.accessYes(a, lang)}
}

// accessYes says what an access card's Oui does, as decideAccess does it.
func (c *core) accessYes(a accessQuestion, lang string) string {
	switch {
	case len(a.Refs) > 0:
		return fmt.Sprintf(tr(lang, "card.yes.release"), strings.Join(a.Refs, ", "))
	case strings.HasPrefix(a.Call, webSearchTool+" "):
		return fmt.Sprintf(tr(lang, "card.yes.search"), c.conf().assistantName())
	case strings.HasPrefix(a.Call, webFetchTool+" "):
		return fmt.Sprintf(tr(lang, "card.yes.page"), c.conf().assistantName())
	case c.taskWaits(a):
		return tr(lang, "card.yes.call")
	case a.Call != "":
		return "" // its text says what it does; its exact call is under Détails
	}
	if a.Need.Category == catDownload {
		return fmt.Sprintf(tr(lang, "card.yes.source"), a.Need.Account)
	}
	return fmt.Sprintf(tr(lang, "card.yes.grant"), c.permissionWords(a.Need, lang))
}

// startOrigin is a task's start card's origin: the task (its text says
// only what it will use), what its Oui does.
func (c *core) startOrigin(taskID, lang string) cardOrigin {
	var o originParts
	o.task = c.titleOfTask(taskID)
	from := o.from(lang)
	return cardOrigin{From: from, Yes: tr(lang, "card.yes.start")}
}
