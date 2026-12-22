package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// talkCore is a conductor's core with a proposal's card on the subject a,
// in front of the user, and b after it. The proposal is a notification rule.
func talkCore(t *testing.T) (*core, convoCard, subjectRow, subjectRow) {
	t.Helper()
	c := conductorCore(t, at(t, "2026-11-04", "23:30"))
	r := proposedRule(t, c, "topic:mail")
	brainSays(c, "a rule?")
	x := cardOf(t, c, cardRule, r.ID)
	a := mustSubject(t, c, "a", 4, cardItemRef(x.ID))
	b := mustSubject(t, c, "b", 3)
	if err := c.bringSubject(a.ID); err != nil {
		t.Fatal(err)
	}
	return c, x, a, b
}

// userSays starts a turn on a message of the user's, as its delivery does.
func userSays(t *testing.T, c *core, text string) int {
	t.Helper()
	seq, err := c.store.addMessage(roleUser, text, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.userSpoke(); err != nil {
		t.Fatal(err)
	}
	c.turn.start(int(seq), int(seq), 0)
	return int(seq)
}

func cardStateOf(t *testing.T, c *core, id int64) string {
	t.Helper()
	x, err := c.card(id)
	if err != nil {
		t.Fatal(err)
	}
	return x.State
}

// writes adds a message of the user's as the workspace does: read by code
// first, then a turn on it. It tells whether it answered the action.
func writes(t *testing.T, c *core, text string) bool {
	t.Helper()
	seq, err := c.store.addMessage(roleUser, text, false)
	if err != nil {
		t.Fatal(err)
	}
	_, ok := c.resolveByText(t.Context(), int(seq), c.subjectFront())
	if err := c.userSpoke(); err != nil {
		t.Fatal(err)
	}
	c.turn.start(int(seq), int(seq), 0)
	return ok
}

func TestSpokenAnswer(t *testing.T) {
	for text, want := range map[string]string{
		"oui": "yes", "Ok !": "yes", "Oui, c'est bon, envoie.": "do", "vas-y": "yes", "oui tu peux l’envoyer": "do", "envoie-le": "do", "send it please": "do", "supprime": "", "oui fusionne": "", "ok c'est parfait merci": "yes",
		"non": "no", "non merci": "no", "laisse tomber": "no",
		"": "", "oui mais plus court": "", "ok attends": "", "n'envoie pas": "", "pas envoie": "", "oui non": "", "envoie ?": "", "ok, et la prod ?": "", "merci": "", "envoie le message à Sam": "do", "envoie à Lina": "", "envoie sans la fin": "", "envoie sans copie": "", "ok si Sam": "", "Sam": "",
		"oui enlève la fin": "", "ça va pas": "", "pas besoin": "",
	} {
		yes, named, ok := spokenAnswer(text, "Envoyer ce message à Sam, sans copie", "Envoyer", "Send")
		got := ""
		switch {
		case ok && yes && named:
			got = "do"
		case ok && yes:
			got = "yes"
		case ok:
			got = "no"
		}
		if got != want {
			t.Errorf("%q is %q, want %q", text, got, want)
		}
	}
}

// Naming the action runs it; a bare yes to what the subject awaits, or to
// anything but the action asked by its name, does not.
func TestYesInFront(t *testing.T) {
	c, x, _, _ := talkCore(t)
	if writes(t, c, "oui") || writes(t, c, "c'est pour qui ?") || writes(t, c, "ok") || cardStateOf(t, c, x.ID) != cardPending {
		t.Fatal("a yes to something else approved it")
	}
	if !writes(t, c, "ok applique") || cardStateOf(t, c, x.ID) != cardApproved {
		t.Fatal("the action named")
	}
	c, x, _, _ = talkCore(t)
	writes(t, c, "c'est quoi ?")
	if _, err := c.voiceAsk(); err != nil {
		t.Fatal(err)
	}
	if !writes(t, c, "non, laisse tomber") || cardStateOf(t, c, x.ID) != cardRejected {
		t.Fatal("a no")
	}
}

// « ok » said of the subject before never reaches the action of the one
// brought meanwhile.
func TestYesNotForTheNextSubject(t *testing.T) {
	c, x, a, b := talkCore(t)
	c.bringSubject(b.ID)
	userSaysIn(c)
	if _, err := c.voiceSet(subjectSetIn{ID: b.ID, Do: decideDone, Words: "ok"}); err != nil || c.subjectFront() != a.ID {
		t.Fatal(err)
	}
	if writes(t, c, "parfait") || cardStateOf(t, c, x.ID) != cardPending {
		t.Fatal("approved the next subject's action")
	}
}

// Brought and asked in the same turn, as Eriphe is told to: a bare yes then
// answers it, at the first time.
func TestYesToTheActionBrought(t *testing.T) {
	c, x, a, b := talkCore(t)
	c.bringSubject(b.ID)
	userSaysIn(c)
	out, err := c.voiceSet(subjectSetIn{ID: b.ID, Do: decideDone, Words: "ok"})
	if raw, _ := json.Marshal(out); err != nil || c.subjectFront() != a.ID || !strings.Contains(string(raw), "ask_yes") {
		t.Fatalf("%s %v", raw, err)
	}
	if _, err := c.voiceAsk(); err != nil {
		t.Fatal(err)
	}
	if !writes(t, c, "oui") || cardStateOf(t, c, x.ID) != cardApproved {
		t.Fatalf("asked twice: %s", cardStateOf(t, c, x.ID))
	}
}

// A held call of a tool's, as the real ones are: their yes runs the calls
// they saw; one added to the card since, and it is asked again.
func TestYesToHeldCalls(t *testing.T) {
	c, node, _ := mailView(t)
	setBrain(c, &BrainConfig{Agent: "sonnet"})
	c.store.set(espaceModeKey, modeFlux)
	l := func(id string) itemLabel { return itemLabel{ID: id, Title: "Mail " + id, Detail: "news@example.org"} }
	add := func(id string) int64 {
		n := askOn(t, c, node, "mcp__monitor__move", moveMail("sam@example.org", "archive", id), l(id))
		c.cardNow(cardCalls, n, "", nodeRef(node))
		c.foldCalls()
		return n
	}
	one := add("m1")
	x := cardOf(t, c, cardCalls, one)
	s := mustSubject(t, c, "Mails", 3, cardItemRef(x.ID))
	if err := c.bringSubject(s.ID); err != nil {
		t.Fatal(err)
	}
	two := add("m2")
	if batchOf(c, two) != one {
		t.Fatal("not on the same card")
	}
	if writes(t, c, "déplace") || cardStateOf(t, c, x.ID) != cardPending {
		t.Fatal("approved a call they had not seen")
	}
	if !writes(t, c, "ok, déplace-les") || cardStateOf(t, c, x.ID) != cardApproved {
		t.Fatalf("seen now, and named: %s", cardStateOf(t, c, x.ID))
	}
}

// Two actions make two subjects: a yes is about one.
func TestOneActionASubject(t *testing.T) {
	c := conductorCore(t, at(t, "2026-11-04", "23:30"))
	if _, err := c.openSubject(subjectRow{Title: "a", Weight: 3, Refs: []string{"card:1", "card:2"}}); err == nil {
		t.Fatal("two actions on one subject")
	}
	s := mustSubject(t, c, "b", 3, "card:1")
	refs := []string{"card:1", "card:2"}
	if _, err := c.editSubject(s.ID, s.Rev, subjectEdit{Refs: &refs}); err == nil {
		t.Fatal("a second action added to a subject")
	}
}

// Asked again by Eriphe, a bare yes is about the action once more.
func TestCardAsk(t *testing.T) {
	c, x, _, _ := talkCore(t)
	writes(t, c, "c'est pour qui ?")
	if _, err := c.voiceAsk(); err != nil {
		t.Fatal(err)
	}
	if cardStateOf(t, c, x.ID) != cardPending {
		t.Fatal("asking approved it")
	}
	c.store.addMessage(roleBrain, "Pour Sam. Je l'envoie ?", true)
	if !writes(t, c, "oui") || cardStateOf(t, c, x.ID) != cardApproved {
		t.Fatal("the yes to the question asked again")
	}
	if _, err := c.voiceAsk(); err == nil {
		t.Error("asked with nothing waiting")
	}
}

// Words that are not the user's, or about something not in front of them
// before they wrote, decide nothing.
func TestYesInFrontRefused(t *testing.T) {
	c, x, _, b := talkCore(t)
	ctx := t.Context()
	for name, taint := range map[string]string{"a page's words": askPrefix + "x", "an untrusted channel": channelPrefix + "door"} {
		seq, _ := c.store.addMessage(roleUser, "applique", false)
		c.store.db.Exec(`UPDATE messages SET taint = ? WHERE seq = ?`, taint, seq)
		if _, ok := c.resolveByText(ctx, int(seq), c.subjectFront()); ok {
			t.Errorf("%s: taken", name)
		}
	}
	seq, _ := c.store.addMessage(roleEvent, "applique", false)
	if _, ok := c.resolveByText(ctx, int(seq), c.subjectFront()); ok {
		t.Error("an event: taken")
	}
	late, _ := c.store.addMessage(roleUser, "applique", false)
	c.bringSubject(b.ID)
	c.bringSubject(mustOpen(t, c, "a").ID)
	if _, ok := c.resolveByText(ctx, int(late), c.subjectFront()); ok {
		t.Error("brought after they wrote: taken")
	}
	c.bringSubject(b.ID)
	if writes(t, c, "applique") {
		t.Error("another subject in front: taken")
	}
	if s := cardStateOf(t, c, x.ID); s != cardPending {
		t.Fatalf("card %s", s)
	}
}

func mustOpen(t *testing.T, c *core, title string) subjectRow {
	t.Helper()
	open, err := c.subjectsOpen()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range open {
		if s.Title == title {
			return s
		}
	}
	t.Fatalf("no subject %s", title)
	return subjectRow{}
}

// An action added to the subject while the user was writing is not what
// their yes is about; nor is a bare yes until they are asked about it.
func TestYesNotForANewAction(t *testing.T) {
	c := conductorCore(t, at(t, "2026-11-04", "23:30"))
	a := mustSubject(t, c, "a", 4)
	c.bringSubject(a.ID)
	r := proposedRule(t, c, "topic:mail")
	brainSays(c, "a rule?")
	x := cardOf(t, c, cardRule, r.ID)
	if held, err := c.editSubject(a.ID, a.Rev, subjectEdit{Refs: &[]string{cardItemRef(x.ID)}}); !held || err != nil {
		t.Fatal(held, err)
	}
	if writes(t, c, "applique") || writes(t, c, "oui") {
		t.Fatal("approved what they had not been asked")
	}
	if !writes(t, c, "applique") {
		t.Fatal("seen now, and named")
	}
}

// Settling what is in front brings the next; correcting it keeps it; only
// the user's words decide.
func TestVoiceDecides(t *testing.T) {
	c, _, a, b := talkCore(t)
	userSays(t, c, "make it shorter")
	if _, err := c.voiceSet(subjectSetIn{ID: a.ID, Do: decideAnswered, Words: "make it shorter"}); err != nil || c.subjectFront() != a.ID {
		t.Fatalf("front %d, %v", c.subjectFront(), err)
	}
	if k := arrivalKinds(t, c); len(k) == 0 || k[len(k)-1] != arrivalDecision {
		t.Errorf("the conductor is not told: %v", k)
	}
	out, err := c.voiceSet(subjectSetIn{ID: a.ID, Do: decideDone, Words: "fine"})
	if err != nil || c.subjectFront() != b.ID || out["front"] == nil {
		t.Fatalf("front %d, %v, %v", c.subjectFront(), out, err)
	}
	if out, err = c.voiceSet(subjectSetIn{ID: b.ID, Do: decideLater, Words: "tomorrow"}); err != nil || c.subjectFront() != 0 || out["front"] != nil {
		t.Fatalf("front %d, %v, %v", c.subjectFront(), out, err)
	}
	c.turn.start(0, 0, 0)
	if _, err := c.voiceSet(subjectSetIn{ID: b.ID, Do: decideDone}); err == nil {
		t.Error("decided without the user")
	}
	c.store.set(espaceModeKey, modeGraph)
	if _, err := c.voiceSet(subjectSetIn{ID: b.ID, Do: decideDone}); !errors.Is(err, errNoVoice) {
		t.Errorf("off: %v", err)
	}
}

// Its turn opens with what is in front, the action that waits there and
// what comes next, instead of the graph's lines.
func TestVoiceLines(t *testing.T) {
	c, _, _, _ := talkCore(t)
	head := c.turnHead(c.notifyClock())
	for _, want := range []string{"« a »", "Action qui attend son oui", "« b »", "subject_set"} {
		if !strings.Contains(head, want) {
			t.Errorf("no %q in\n%s", want, head)
		}
	}
	if n := len([]rune(talkPrompt)); n > 3000 {
		t.Errorf("read at every turn, its rules are %d runes", n)
	}
	c.store.set(espaceModeKey, modeGraph)
	if head := c.turnHead(c.notifyClock()); strings.Contains(head, "subject_set") || !strings.Contains(head, "de nouveau le graphe") {
		t.Errorf("back on the graph, it is not told: %s", head)
	}
	if head := c.turnHead(c.notifyClock()); strings.Contains(head, "graphe") {
		t.Error("told twice")
	}
}

// What the user writes while Eriphe works reaches it at once, once.
func TestUserJoinsTheTurn(t *testing.T) {
	c, _, _, _ := talkCore(t)
	c.store.setDeviceStatus("nas", true, []byte(`{"runtimes":["claude-code"],"tells_at_work":true}`))
	c.store.insertTask(&TaskRow{ID: "b-1", Kind: "brain", Device: "nas", Runtime: "claude-code", State: stateRunning})
	setBrainTask(c, "b-1")
	task, _ := c.store.task("b-1")
	join := func() int {
		if err := c.joinConversation(t.Context(), theBrain(c), task); err != nil {
			t.Fatal(err)
		}
		items, _ := c.store.inbox("b-1")
		return len(items)
	}
	ev, _ := c.store.addMessage(roleEvent, "an event", false)
	c.turn.start(0, 0, 0)
	if join() != 0 {
		t.Fatal("an event cut its turn")
	}
	seq, _ := c.store.addMessage(roleUser, "wait", false)
	if join() != 1 || join() != 1 {
		t.Fatal("not handed once")
	}
	items, _ := c.store.inbox("b-1")
	if text, _ := items[0].Data["text"].(string); items[0].Data["now"] != true || !strings.Contains(text, "wait") || !strings.Contains(text, "an event") {
		t.Errorf("handed %+v", items[0].Data)
	}
	if from, to := c.turn.span(); from != int(ev) || to != int(seq) || !c.turnAnswersUser() || !c.turnFromUser() {
		t.Errorf("turn %d-%d", from, to)
	}
	c.store.set(espaceModeKey, modeGraph)
	c.store.addMessage(roleUser, "again", false)
	if join() != 1 {
		t.Error("off, it is cut")
	}
}

// Their words are about what their screen showed; through a channel, about
// the question asked by its name.
func TestYesToWhatTheySaw(t *testing.T) {
	c, x, _, b := talkCore(t)
	says := func(text string, saw int64) bool {
		seq, _ := c.store.addMessage(roleUser, text, false)
		_, ok := c.resolveByText(t.Context(), int(seq), saw)
		return ok
	}
	if says("applique", b.ID) {
		t.Error("about another subject")
	}
	if says("applique", 0) {
		t.Error("from a channel, with nothing asked")
	}
	userSaysIn(c)
	if _, err := c.voiceAsk(); err != nil {
		t.Fatal(err)
	}
	if !says("oui", 0) || cardStateOf(t, c, x.ID) != cardApproved {
		t.Error("the question asked by its name")
	}
}

// userSaysIn starts a turn on a message of the user's.
func userSaysIn(c *core) {
	seq, _ := c.store.addMessage(roleUser, "?", false)
	c.turn.start(int(seq), int(seq), 0)
}

// What Eriphe opens or writes at length beside a scene takes nothing of the
// screen: only a note it shows does.
func TestTheSceneStays(t *testing.T) {
	c, _, _, _ := talkCore(t)
	userSaysIn(c)
	was, _ := c.lastShown()
	if _, err := c.brainNodeOpen(t.Context(), brainNodeOpenIn{Description: "Un but.", Title: "Une recherche"}); err != nil {
		t.Fatal(err)
	}
	c.turn.answersUser()
	c.store.addMessage(roleBrain, strings.Repeat("Une longue réponse. ", 200), true)
	c.fileTurnAnswer()
	if x, _ := c.lastShown(); x.Seq != was.Seq {
		t.Fatalf("over the scene: %+v", x)
	}
}
