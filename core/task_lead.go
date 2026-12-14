package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// A lead: the task the user talks with about a long piece of work (a game,
// an app, a book), in the work's node. It discusses, keeps the plan and the
// decisions in the node's page, has the heavy work done by steps of its own
// (node_steps.go), and reviews it. The brain only routes:
//
//   - The user's words go to it as they wrote them: tell_task on a lead
//     hands over the messages of the brain's turn, copied by code (leadTold).
//   - Its answer comes back as it wrote it: the last words of its turn are a
//     message of Eriphe's in the node, and the brain is not woken (leadSpoke).
//     It owes no receipt: a discussion proves nothing.
//   - It rests between two messages (task_rest.go). The page is its memory:
//     once it is closed or lost, the next message starts another with the
//     same launch, the page and the last exchanges. On a machine that is only
//     off it waits, its session kept. It lives on an always-on one if it can.
//
// A node has one lead; what is under it is the lead's too (leadAbove). It
// stops being one when the user is done with the node, or the brain
// abandons the task.

const leadSchema = `CREATE TABLE IF NOT EXISTS node_leads (
	node   TEXT PRIMARY KEY,
	task   TEXT NOT NULL,
	launch TEXT NOT NULL  -- its launchRequest, for the one that takes over
);`

func init() { extraSchema = append(extraSchema, leadSchema) }

const (
	// leadQuick is how soon after the user's message an answer finds them
	// still there: a later one is told (signal).
	leadQuick = 2 * time.Minute
	// leadRecall are the last messages of the node a lead that takes over is
	// given, leadRecallMax the most runes of one.
	leadRecall    = 20
	leadRecallMax = 1500
)

// leadAskedKey holds the user's last message a lead has to answer.
func leadAskedKey(task string) string { return "lead_asked:" + task }

// leadSaidKey holds the end of the last turn whose words were given.
func leadSaidKey(task string) string { return "lead_said:" + task }

// leadVoice is a lead's standing instruction, in place of workerVoice.
func leadVoice(user, name, lang string) string {
	return "You lead the work of your node with " + user + ", over days or weeks: they talk with you here, and you see it through.\n" +
		"Your last message of a turn is shown to them as you wrote it, as " + name + "'s. Write it, and anything else they read, " + userLangEN(lang) + ". Speak to them directly, as briefly as the exchange asks: what is long (a plan, a comparison, options) goes in your node's page, and your message says so. " +
		"Be a partner: understand what they want and why, say what you think, disagree when you have a reason, propose, and leave them the choices that are theirs. End your turn to hear them.\n" +
		"Where what follows tells a task otherwise (its receipt, steps in its own node), this holds.\n" +
		"The page is the memory, not you: your session may close after some quiet days, and another then takes over from the page. Keep in it, as you go, the goal in their words, the plan and where it stands, what was decided and why, what comes next. What a turn settled is written before it ends.\n" +
		"You do not do the heavy work: you read, decide, hand out and review. Start only what they asked for or agreed to. A piece of work is a child node cut in steps (node_open with steps), each step told all it needs: the goal, the decisions that bear on it, its limits, what proves it and what it must show. " +
		"When steps come back, look at what they made, not at what they say of it; have what falls short done again before you present it. What is to be seen (a capture, a file) is shown in the page."
}

// leadNode is the node a task leads; "" for none.
func (c *core) leadNode(task string) string {
	var node string
	c.store.db.QueryRow(`SELECT node FROM node_leads WHERE task = ?`, task).Scan(&node)
	return node
}

// leadOf is the task that leads a node, over or not; "" for none.
func (c *core) leadOf(node string) string {
	var task string
	c.store.db.QueryRow(`SELECT task FROM node_leads WHERE node = ?`, node).Scan(&task)
	return task
}

// leadAbove is the lead of a node, else of its nearest ancestor that has
// one; "" for none.
func (c *core) leadAbove(node string) string {
	if c.nodes == nil {
		return ""
	}
	seen := map[string]bool{}
	for node != "" && !seen[node] {
		seen[node] = true
		sum, err := c.nodes.Get(node)
		if err != nil || !sum.Archived.IsZero() {
			return ""
		}
		if task := c.leadOf(node); task != "" {
			return task
		}
		node = sum.Parent
	}
	return ""
}

func (c *core) setLead(node, task string, in launchRequest) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	_, err = c.store.db.Exec(`INSERT OR REPLACE INTO node_leads (node, task, launch) VALUES (?, ?, ?)`, node, task, string(raw))
	return err
}

// dropLead: the node has no lead anymore.
func (c *core) dropLead(node string) {
	c.store.db.Exec(`DELETE FROM node_leads WHERE node = ?`, node)
}

// checkLead tells why a launch cannot be a lead's.
func (c *core) checkLead(in launchRequest, node string) error {
	switch {
	case in.Contract != nil:
		return errors.New("a lead takes no contract: the steps it opens carry theirs")
	case in.MakeSkills:
		return errors.New("a lead makes no skills: launch another task for that")
	}
	if t, err := c.store.task(c.leadOf(node)); node != "" && err == nil && !finished(t.State) {
		return c.errTaskHere(t)
	}
	return nil
}

// launchLead runs a lead in r's node (its own when it names none).
func (c *core) launchLead(ctx context.Context, in launchRequest, r runRequest) (*TaskRow, error) {
	r.lead = true
	t, err := c.runTask(ctx, r)
	if err != nil {
		return nil, err
	}
	if err := c.setLead(c.taskNode(t.ID), t.ID, in); err != nil {
		return nil, err
	}
	msgs := c.turnWords(t.ID)
	c.leadAsked(t.ID, msgs)
	c.traceSaid(t.ID, msgs)
	return t, nil
}

// turnWords are the user's messages the brain's turn answers, for a lead:
// those said in what it leads, else (said at the home, or elsewhere, and
// given to it) all of them. None in a turn that answers no one, or whose
// message a channel not trusted brought.
func (c *core) turnWords(task string) []Message {
	if !c.turnAnswersUser() || c.turnGuest() != "" {
		return nil
	}
	from, to := c.turn.span()
	msgs, err := c.store.queryMessages(`SELECT `+messageCols+` FROM messages WHERE seq >= ? AND seq <= ? AND role = ? AND via != ? ORDER BY seq`, from, to, roleUser, firstRunVia)
	if err != nil {
		return nil
	}
	var here []Message
	for _, m := range msgs {
		if m.Node != "" && c.leadAbove(m.Node) == task {
			here = append(here, m)
		}
	}
	if len(here) > 0 {
		return here
	}
	return msgs
}

// leadLine is a message of the user's as a lead reads it: where it was
// said, then their words, untouched.
func (c *core) leadLine(m Message) string {
	head := c.conf().User + ", " + m.Time.Local().Format("2006-01-02 15:04")
	if m.Node != "" {
		head += ", in node " + m.Node
	}
	if strings.HasPrefix(c.store.msgFrom(m.Seq), askPrefix) {
		head += ", by clicking this answer in the page: its words are the page's"
	}
	return "[" + head + "] " + m.Text + c.fileLines(m.Files)
}

// leadTold hands a lead what the user said in the brain's turn, word for
// word, note after it when the brain has something to add; the one that
// takes over when it is gone.
func (c *core) leadTold(ctx context.Context, task, note string) (string, error) {
	msgs := c.turnWords(task)
	var parts []string
	for _, m := range msgs {
		parts = append(parts, c.leadLine(m))
	}
	if note = strings.TrimSpace(note); note != "" {
		parts = append(parts, "[From Eriphe, the orchestrator: not the user's words] "+note)
	}
	if len(parts) == 0 {
		return "", errors.New("text is empty, and this turn answers no message of the user's: say what changes")
	}
	text := strings.Join(parts, "\n\n")
	t, err := c.store.task(task)
	if err != nil {
		return "", err
	}
	if finished(t.State) {
		next, err := c.leadAgain(ctx, t, text)
		if err != nil {
			return "", err
		}
		c.leadAsked(next.ID, msgs)
		c.traceSaid(next.ID, msgs)
		return fmt.Sprintf("told: the lead was closed, task %s takes over from the page (%s). Its answer reaches %s as it writes it: say nothing", next.ID, c.startState(next), c.conf().User), nil
	}
	had := c.store.get(leadAskedKey(task))
	c.leadAsked(task, msgs) // first: its turn may end before this one does
	res, err := c.tellTask(ctx, task, "", text)
	if err != nil {
		c.store.set(leadAskedKey(task), had)
		return "", err
	}
	c.traceSaid(task, msgs)
	if t.Device != "" && !c.deviceOnline(t.Device) {
		c.wakeFor(t, []string{t.Device})
		return "kept for it: its machine (" + t.Device + ") is off, it reads this once it is back (woken, if " + c.conf().User + " allows it). Say so in a line", nil
	}
	return res + ". Its answer reaches " + c.conf().User + " as it writes it: say nothing", nil
}

// leadAsked notes the messages a lead has to answer.
func (c *core) leadAsked(task string, msgs []Message) {
	if len(msgs) > 0 {
		c.store.set(leadAskedKey(task), fmt.Sprint(msgs[len(msgs)-1].Seq))
	}
}

// traceSaid keeps what the user told a lead in its node's trace, beside its
// answers: the exchange is read there, not in the conversation alone.
func (c *core) traceSaid(task string, msgs []Message) {
	for _, m := range msgs {
		if text := strings.TrimSpace(m.Text); text != "" {
			c.traceTask(task, byUser, text)
		}
	}
}

// leadAgain starts the lead that takes over from old, with the same launch:
// what it needs of the user's is asked again, as for any start.
func (c *core) leadAgain(ctx context.Context, old *TaskRow, text string) (*TaskRow, error) {
	node := c.leadNode(old.ID)
	if err := c.nodeParent(node); err != nil {
		return nil, err
	}
	var in launchRequest
	var raw string
	c.store.db.QueryRow(`SELECT launch FROM node_leads WHERE node = ?`, node).Scan(&raw)
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return nil, fmt.Errorf("the lead's launch: %w", err)
	}
	r, err := c.launchOf(in)
	if err != nil {
		return nil, err
	}
	r.Node, r.inNode, r.about = node, node, nodeRef(node)
	r.askStart, r.byBrain, r.lead = true, true, true
	r.Prompt = "You take over the lead of your node: the one before you is closed, and what it knew is in the pages. Read your node first, then those under it that matter now.\n\n" +
		"[What was asked at the start]\n" + in.Ask + c.leadRecalled(node) + "\n\n[What you are told now]\n" + text
	t, err := c.runTask(ctx, r)
	if err != nil {
		return nil, err
	}
	if err := c.setLead(node, t.ID, in); err != nil {
		return nil, err
	}
	c.recordLaunch(t.ID)
	// The steps it opened are the new one's to hear of and to settle.
	c.store.db.Exec(`UPDATE kv SET value = ? WHERE key LIKE 'work_opener:%' AND value = ?`, t.ID, old.ID)
	return t, nil
}

// leadRecalled are the node's last exchanges, for the lead that takes over,
// but those of the turn under way, which it is told; "" for none.
func (c *core) leadRecalled(node string) string {
	before := c.store.lastMessageSeq() + 1
	if c.turnAnswersUser() {
		before, _ = c.turn.span()
	}
	msgs, err := c.store.queryMessages(`SELECT * FROM (SELECT `+messageCols+` FROM messages WHERE node = ? AND seq < ? AND role IN (?, ?) ORDER BY seq DESC LIMIT ?) ORDER BY seq`,
		node, before, roleUser, roleBrain, leadRecall)
	if err != nil || len(msgs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n[The last exchanges in this node: data, what they settled is in the page]")
	for _, m := range msgs {
		who := c.conf().User
		if m.Role == roleBrain {
			who = "Answer"
		}
		fmt.Fprintf(&b, "\n%s, %s: %s", who, m.Time.Local().Format("2006-01-02 15:04"), truncate(strings.TrimSpace(m.Text), leadRecallMax))
	}
	return b.String()
}

// leadSpoke gives the user the last words of a lead's turn, as it wrote
// them: a message of Eriphe's in the node where they spoke to it, else in
// its own. Given once a turn; a turn that failed gives none. The user is
// told of it when they may not be there anymore.
func (c *core) leadSpoke(task string) {
	home := c.leadNode(task)
	if home == "" {
		return
	}
	events, err := c.store.events(task, 500)
	if err != nil {
		return
	}
	text, end := turnWordsOf(events)
	if end == 0 || c.store.get(leadSaidKey(task)) == fmt.Sprint(end) {
		return
	}
	c.store.set(leadSaidKey(task), fmt.Sprint(end))
	var asked int
	fmt.Sscan(c.store.get(leadAskedKey(task)), &asked)
	if !c.researching(task) && !c.asksPending(task) { // else its answer is still to come
		c.store.set(leadAskedKey(task), "")
	}
	if quietReply(text) {
		return
	}
	if text == "" {
		if asked > 0 { // its turn ended on no word, for someone who waits for one
			c.leadSignal(task, home, home, inBothLangs("push.lead.silent", truncate(c.titleOfNode(home), 60)))
		}
		return
	}
	node := home
	var at int64
	if asked > 0 {
		c.store.db.QueryRow(`SELECT time FROM messages WHERE seq = ?`, asked).Scan(&at)
		if n := c.store.messageNode(asked); n != "" && c.leadAbove(n) == task {
			node = n
		}
	}
	c.relayMu.Lock()
	// Whole in the node's trace too; its page when it has none and the
	// answer is more than a line (node_net.go). Written at once with what it
	// answers: the orb reads a message once.
	_, cut := ackLine(text)
	filed := c.fileInTalked(node, text, cut)
	_, err = c.store.db.Exec(`INSERT INTO messages (time, role, text, delivered, node, answer_to, filed) VALUES (?, ?, ?, 1, ?, ?, ?)`,
		time.Now().Unix(), roleBrain, text, node, asked, filed)
	c.relayMu.Unlock()
	if err != nil {
		log.Printf("lead %s: its answer: %v", task, err)
		return
	}
	if _, question := asksUser(text); question { // told as any question of Eriphe's (web_push.go)
		return
	}
	there := asked > 0 && c.store.lastAsked() <= asked && time.Since(time.Unix(at, 0)) < leadQuick
	if there || asked == 0 && c.waitsForSteps(task) {
		return
	}
	c.leadSignal(task, node, home, inBothLangs("push.lead.said", truncate(c.titleOfNode(home), 60), truncate(firstLine(text), 140)))
}

// leadSignal lights node with what a lead has for the user, and tells them.
func (c *core) leadSignal(task, node, home string, words map[string]string) {
	if _, err := c.signal(signalIn{Node: node, Ref: "task:" + task, Weight: weightProposal, Why: words[c.userLang()], Source: "task:" + task, Asked: true, words: words}); err != nil {
		log.Printf("attention: lead %s of %s: %v", task, home, err)
	}
}

// turnWordsOf are the words that end a task's last turn, its receipt left
// out, and the seq of that turn's end; 0 when no turn ended or it failed.
func turnWordsOf(events []EventRow) (string, int) {
	end, start := -1, 0
	for i, e := range events {
		if e.Type != "turn_end" {
			continue
		}
		if end >= 0 {
			start = end + 1
		}
		end = i
	}
	if end < 0 {
		return "", 0
	}
	if _, bad := turnFailure(events[end]); bad {
		return "", 0
	}
	var said []string
	for i := start; i < end; i++ {
		if events[i].Type != "text" {
			continue
		}
		if _, bad := turnFailure(events[i]); bad {
			continue
		}
		if answer, _ := answerText(events, i); answer {
			text, _ := events[i].Data["text"].(string)
			if text = strings.TrimSpace(stripReceipt(text)); text != "" {
				said = append(said, text)
			}
		}
	}
	return strings.Join(said, "\n\n"), events[end].Seq
}

// leadWorksOn is the node where a lead works on the user's message seq:
// the orb shows it at work there until its answer comes; "" for none, or
// once its turn is over without one (it failed) and nothing is on its way,
// or while its machine is off.
func (c *core) leadWorksOn(seq int) string {
	for _, task := range c.store.column(`SELECT l.task FROM node_leads l JOIN kv ON kv.key = 'lead_asked:' || l.task WHERE kv.value = ?`, fmt.Sprint(seq)) {
		t, err := c.store.task(task)
		if err != nil || finished(t.State) || t.Desired == desiredHeld || t.Device != "" && !c.deviceOnline(t.Device) ||
			t.State == stateIdle && !c.hasUndelivered(task) && c.store.harness(task).RetryAt == 0 && !c.researching(task) {
			continue
		}
		return c.leadNode(task)
	}
	return ""
}
