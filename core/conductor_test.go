package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
)

// conductorCore is a core with a graph, a brain and its conductor on, its
// clock at now in the user's zone.
func conductorCore(t *testing.T, now time.Time) *core {
	t.Helper()
	c, _ := attentionCore(t, now)
	setBrain(c, &BrainConfig{Agent: "sonnet"})
	m := *c.conf()
	withConductor(&m, m.Assistants)
	c.snap.Store(&m)
	c.store.set(espaceModeKey, modeFlux)
	return c
}

func arrivalKinds(t *testing.T, c *core) []string {
	t.Helper()
	list, err := c.unreadArrivals()
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, a := range list {
		out = append(out, a.Kind)
	}
	return out
}

// The conductor is there with a brain, off until it is turned on, and
// gets nothing meanwhile. It never talks to the user nor launches as the
// brain does.
func TestConductorOffByDefault(t *testing.T) {
	c := brainCore(t, &BrainConfig{})
	a, ok := c.conf().Assistants[conductorAssistant]
	if !ok || !a.can(powerKeepsQueue) || a.can(powerTalksToUser) || a.can(powerReceivesConversation) || a.can(powerLaunchesTasks) {
		t.Fatalf("conductor %+v", a)
	}
	c.arrive(arrivalEvent, "", "", "something")
	c.tendAssistants(t.Context(), "tok")
	if len(tasksOfKind(t, c.core, assistantRoleConductor)) != 0 || len(arrivalKinds(t, c.core)) != 0 {
		t.Fatal("off, it works")
	}
	c.store.set(espaceModeKey, modeFlux)
	c.tendAssistants(t.Context(), "tok")
	if len(tasksOfKind(t, c.core, assistantRoleConductor)) != 1 {
		t.Fatal("on, it does not start")
	}
	if c.brainTaskID() == c.assistantStatus(conductorAssistant).Task {
		t.Fatal("taken for the brain")
	}
	c.store.set(espaceModeKey, modeGraph)
	c.tendAssistants(t.Context(), "tok")
	if c.store.get("brain_stopped:"+c.assistantStatus(conductorAssistant).Task) == "" {
		t.Fatal("turned off, it goes on")
	}
}

// All that waits goes in one turn, once, with the subjects and what the
// user decided; the conversation has none of it.
func TestConductorReadsInOneTurn(t *testing.T) {
	c := conductorCore(t, at(t, "2026-11-04", "23:30")) // no ideas at night
	ctx := t.Context()
	c.store.insertTask(&TaskRow{ID: "q-1", Kind: assistantRoleConductor, Device: "nas", Runtime: "claude-code", State: stateIdle})
	a := c.conf().Assistants[conductorAssistant]
	task, _ := c.store.task("q-1")
	if started, err := c.deliverArrivals(ctx, a, task); started || err != nil {
		t.Fatalf("a turn for nothing: %v", err)
	}
	n := workNode(t, c, "")
	c.nodeEvent(n, "an exception", false)
	c.nodeEvent(n, "the user said yes, it is done", true)
	c.signal(signalIn{Node: n, Ref: "mail:1", Weight: 4, Why: "a bill is due"})
	s := mustSubject(t, c, "the bill", 4, "mail:1")
	c.decideSubject(s.ID, decideDone, "paid already")
	mustSubject(t, c, "a trip", 3)
	if k := arrivalKinds(t, c); !slices.Equal(k, []string{arrivalEvent, arrivalEvent, arrivalAttention, arrivalDecision}) {
		t.Fatalf("arrivals %v", k)
	}
	if msgs, _ := c.store.undelivered(); len(msgs) != 1 || !msgs[0].UserAct {
		t.Fatalf("the brain hears %+v", msgs)
	}
	if started, err := c.deliverArrivals(ctx, a, task); !started || err != nil {
		t.Fatalf("no turn: %v", err)
	}
	items, _ := c.store.inbox("q-1")
	if len(items) != 1 {
		t.Fatalf("%d messages, want one", len(items))
	}
	text, _ := items[0].Data["text"].(string)
	for _, want := range []string{"an exception", "it is done", "a bill is due", "paid already", "a trip", "ref mail:1"} {
		if !strings.Contains(text, want) {
			t.Errorf("not told %q in\n%s", want, text)
		}
	}
	if len(arrivalKinds(t, c)) != 0 {
		t.Error("read twice")
	}
	if msgs, _ := c.store.undelivered(); len(msgs) != 1 {
		t.Error("its turn took the brain's messages")
	}
}

// A task's end is the conductor's, with its report; the brain hears of it
// only when the conductor is off.
func TestTaskEndGoesToTheConductor(t *testing.T) {
	for _, on := range []bool{true, false} {
		c := conductorCore(t, at(t, "2026-11-04", "23:30"))
		if !on {
			c.store.set(espaceModeKey, modeGraph)
		}
		tk, err := c.runTask(t.Context(), runRequest{Title: "Study", Prompt: "Study."})
		if err != nil {
			t.Fatal(err)
		}
		c.store.updateTask(tk.ID, map[string]any{"state": stateFailed})
		c.notifyBrain(tk.ID, stateFailed)
		msgs, _ := c.store.undelivered()
		if told := len(arrivalKinds(t, c)) == 1; told != on || (len(msgs) == 1) == on {
			t.Errorf("on %v: conductor told %v, brain's messages %d", on, told, len(msgs))
		}
	}
}

// What the conductor launches is asked by an event, even while the brain
// answers the user: never by the user, who hears nothing of its end.
func TestConductorLaunchIsNotTheUsers(t *testing.T) {
	c := conductorCore(t, at(t, "2026-11-04", "10:00"))
	seq, _ := c.store.addMessage(roleUser, "do something else", false)
	c.turn.start(int(seq), int(seq), 0)
	if !c.turnFromUser() || !c.turnAnswersUser() {
		t.Fatal("the brain's turn is not the user's")
	}
	out, err := c.conductorLaunch(t.Context(), conductorLaunchIn{Title: "Check", Ask: "Check it.",
		Resources: []ResourceRef{{Kind: resRepo, Ref: "owner/repo", Access: accessWrite}}})
	if err != nil {
		t.Fatal(err)
	}
	id := out["task"].(string)
	if c.userLaunched(id) {
		t.Error("counted as the user's")
	}
	if o := c.originOf(c.taskNode(id)); o == nil || o.By != nodefile.OpenedEvent || o.Msg != 0 {
		t.Errorf("origin %+v", o)
	}
	if got, _ := c.store.task(id); got.Desired == desiredRunning && len(c.proposedStarts()) == 0 {
		t.Error("lent a repository to write without the user's yes")
	}
	c.signalTaskEnded(id, stateIdle)
	if attentionOf(c, "task:"+id) != nil {
		t.Error("its end was sent to the user")
	}
}

// A write on a subject the user decided on is refused with their words.
func TestConductorEditTellsTheDecision(t *testing.T) {
	c := conductorCore(t, at(t, "2026-11-04", "10:00"))
	s := mustSubject(t, c, "a", 3)
	c.decideSubject(s.ID, decideAnswered, "make it shorter")
	_, err := c.conductorEdit(subjectEditIn{ID: s.ID, Rev: s.Rev, Close: true})
	if err == nil || !strings.Contains(err.Error(), "make it shorter") {
		t.Fatalf("%v", err)
	}
}

// Ideas come after what is awaited, whatever they weigh, three at most;
// more are looked for by day, when few wait, and not again at once.
func TestConductorIdeas(t *testing.T) {
	c := conductorCore(t, at(t, "2026-11-04", "10:00"))
	idea := func(title string) error {
		_, err := c.openSubject(subjectRow{Title: title, Weight: 4, Idea: true, Author: byKeeper})
		return err
	}
	idea("i1")
	if s, _ := c.subjectsOpen(); len(s) != 1 || s[0].Weight != ideaWeight {
		t.Fatalf("an idea weighs what it says: %+v", s)
	}
	mustSubject(t, c, "a", 2)
	wantTitles(t, c, "a", "i1")
	c.ideasWanted(time.Now())
	c.ideasWanted(time.Now())
	if k := arrivalKinds(t, c); !slices.Equal(k, []string{arrivalIdeas}) {
		t.Fatalf("arrivals %v", k)
	}
	idea("i2")
	idea("i3")
	if idea("i4") == nil {
		t.Error("a fourth idea waits")
	}
	c.ideasWanted(time.Now().Add(2 * ideasEvery))
	if k := arrivalKinds(t, c); len(k) != 1 {
		t.Errorf("more looked for while enough wait: %v", k)
	}
	night := conductorCore(t, at(t, "2026-11-04", "23:30"))
	night.ideasWanted(time.Now())
	if k := arrivalKinds(t, night); len(k) != 0 {
		t.Errorf("at night: %v", k)
	}
}

// Its tools are relayed to its task alone, and none is the brain's.
func TestConductorServerRelay(t *testing.T) {
	c := conductorCore(t, at(t, "2026-11-04", "10:00"))
	c.store.registerDevice("pc", hashSecret("device-secret"))
	for id, kind := range map[string]string{"q-1": assistantRoleConductor, "b-1": "brain", "t-1": "worker"} {
		c.store.insertTask(&TaskRow{ID: id, Kind: kind, Device: "pc", Runtime: "claude-code", State: stateRunning})
	}
	mux := http.NewServeMux()
	mux.Handle("/v1/device/tasks/{id}/mcp/{server}", c.taskMCPHandler())
	srv := httptest.NewServer(mux)
	defer srv.Close()
	session := func(task, server string) (*mcp.ClientSession, error) {
		hc := &http.Client{Transport: headerTransport{"Authorization": "Bearer device-secret", "Eriphe-Device": "pc"}}
		tr := &mcp.StreamableClientTransport{Endpoint: srv.URL + "/v1/device/tasks/" + task + "/mcp/" + server, HTTPClient: hc, MaxRetries: -1}
		return mcp.NewClient(&mcp.Implementation{Name: "relay"}, nil).Connect(context.Background(), tr, nil)
	}
	cs, err := session("q-1", queueServer)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "subject_open", Arguments: map[string]any{
		"title": "a bill", "awaits": "pay it", "show": "the bill", "weight": 4}})
	if err != nil || res.IsError {
		t.Fatalf("subject_open: %+v, %v", res, err)
	}
	wantTitles(t, c, "a bill")
	for _, x := range [][2]string{{"b-1", queueServer}, {"t-1", queueServer}, {"q-1", selfServer}} {
		if _, err := session(x[0], x[1]); err == nil {
			t.Errorf("%s reached %s", x[0], x[1])
		}
	}
}

// A subject's last day may be given as a day, the user's, whole.
func TestParseExpiry(t *testing.T) {
	zone := time.FixedZone("test", 3600)
	for in, want := range map[string]string{"": "0001-01-01T00:00:00Z", "2026-12-31": "2026-12-31T23:00:00Z", "2026-12-31T10:00:00Z": "2026-12-31T10:00:00Z"} {
		if at, err := parseExpiry(in, zone); err != nil || at.UTC().Format(time.RFC3339) != want {
			t.Errorf("%q: %v, %v", in, at, err)
		}
	}
	if _, err := parseExpiry("tomorrow", zone); err == nil {
		t.Error("tomorrow accepted")
	}
}
