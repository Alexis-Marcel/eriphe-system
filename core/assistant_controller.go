package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The assistant controller: one loop keeps every assistant's task as its
// spec says. An enabled assistant has exactly one task running; one that
// fails is started again after a wait, resuming its session while that
// works and stays cheap (its role's SessionTokens and ResumeIdle); a
// session grown past SessionTokens starts fresh at its next idle; a change
// of its agent, instructions or tools restarts it once its turn is over;
// a disabled or removed one has its task stopped. What an assistant is
// comes from its role's card, what wakes it from its
// triggers' cards: the controller never asks for a name.

// assistantRole is a role's card: what an assistant of that role gets and
// does. A new role is one more card (brain.go has the brain's).
type assistantRole struct {
	// What its assistants may do (assistantPowers): checked where it is
	// decided, never read from a name. An assistant has these or fewer
	// (Assistant.Powers); DefaultPowers when its spec names none, all of
	// Powers when DefaultPowers is empty.
	Powers        []string
	DefaultPowers []string
	Prompt        string   // its built-in standing instructions
	StartPrompt   string   // its first turn, unless firstPrompt gives it
	Triggers      []string // its triggers when its spec names none
	// The kinds of trigger its assistants may have; empty: those of Triggers.
	Wakes []string
	// The device profile that keeps its sessions between its tasks;
	// assistant-<name> by default.
	Profile      string
	FreeReads    bool     // the catalog's believed reads: in its grant, allowed in advance
	Network      bool     // the system network: it reaches eriphe-core by name
	Streams      bool     // its text as it is written, for its triggers' wrote
	AllowedTools []string // its harness's own tools allowed in advance
	// HarnessTools are the only harness tools it keeps (Claude Code's
	// --tools); empty keeps them all.
	HarnessTools []string
	Server       string // the name of its own MCP server, relayed by its device to its task alone (serve)
	NoWebSearch  string // told in its instructions when its harness cannot search the web
	// Effort is how hard its agent thinks (Claude Code's effort level: low,
	// medium, high); empty leaves the agent's own.
	Effort string
	// Fresh: each of its tasks starts a new session, never resuming the
	// last one: each of its turns carries all it needs.
	Fresh bool
	// SessionTokens and ResumeIdle bound the session a new task resumes:
	// past either (its last turn's context per call, the time since that
	// turn ended) the task starts a fresh session instead, its role's
	// first turn carrying the conversation over. Each resumed call reads the
	// whole history, and a cache older than an hour is written again in
	// full. Zero: no bound.
	// SessionTokens bounds a running session too: past it, the session
	// starts fresh at its next idle (sessionOutgrown).
	// ResumeIdleFloor: a session under it is resumed even after the pause,
	// its cache cheap to write again and its detail more than the pack's.
	SessionTokens   int64
	ResumeIdle      time.Duration
	ResumeIdleFloor int64

	// Hooks; nil does nothing.
	instructions func(c *core, a Assistant, prompt string) string // completes its standing prompt
	firstPrompt  func(c *core, a Assistant, resume bool) string   // its first turn
	// started runs after its task is created; its status still names the
	// previous task, and Refresh says whether that one's session outgrew
	// SessionTokens.
	started func(c *core, a Assistant, t *TaskRow, resumed bool)
	// permission is its approval path; nil refuses everything: an
	// assistant works through its MCP tools.
	permission func(c *core, ctx context.Context, a Assistant, t *TaskRow) error
	failing    func(c *core, a Assistant) // its starts keep failing
	serve      func(c *core) *mcp.Server  // its Server
	off        func(c *core) bool         // its assistants are stopped, as disabled ones
}

// assistantRoles by name. Each card registers itself (init).
var assistantRoles = map[string]assistantRole{}

// What a role's assistants may do.
const (
	// It speaks to the user: what it writes goes to the conversation.
	powerTalksToUser = "talksToUser"
	// It may have the conversation trigger: the user's messages and the
	// tasks' events. One enabled assistant at most has it.
	powerReceivesConversation = "receivesConversation"
	// It has eriphe-core's own MCP tools (selfServer): it starts, follows
	// and stops tasks, and reads and writes the graph.
	powerLaunchesTasks = "launchesTasks"
	// It lends the tasks it starts their resources (run_task's).
	powerLendsResources = "lendsResources"
	// It tells the user something on its own, with notify: the code decides
	// when, as for the brain's (assistant_tools.go).
	powerNotifies = "notifies"
)

// The closed list of powers. An assistant other than the brain never talks
// to the user nor launches a task: it reports to the brain, the only voice
// and the only orchestrator, or notifies when the user gave it that power.
var assistantPowers = []string{powerTalksToUser, powerReceivesConversation, powerLaunchesTasks, powerLendsResources,
	powerNotifies}

func (r assistantRole) can(power string) bool { return slices.Contains(r.Powers, power) }

func (r assistantRole) defaultPowers() []string {
	if len(r.DefaultPowers) > 0 {
		return r.DefaultPowers
	}
	return r.Powers
}

// wakes are the kinds of trigger its assistants may have.
func (r assistantRole) wakes() []string {
	if len(r.Wakes) > 0 {
		return r.Wakes
	}
	var out []string
	for _, t := range r.Triggers {
		out = append(out, triggerKind(t))
	}
	return out
}

// checkPowers tells whether powers hold together: what hears the
// conversation answers in it, and only what starts tasks lends to them.
func checkPowers(ps []string) error {
	for _, p := range ps {
		if !slices.Contains(assistantPowers, p) {
			return fmt.Errorf("unknown power %q", p)
		}
	}
	switch {
	case slices.Contains(ps, powerReceivesConversation) && !slices.Contains(ps, powerTalksToUser):
		return fmt.Errorf("%s needs %s", powerReceivesConversation, powerTalksToUser)
	case slices.Contains(ps, powerLendsResources) && !slices.Contains(ps, powerLaunchesTasks):
		return fmt.Errorf("%s needs %s", powerLendsResources, powerLaunchesTasks)
	}
	return nil
}

// checkTriggers tells whether triggers are of kinds the role allows, each
// with an argument its card accepts.
func checkTriggers(r assistantRole, triggers []string) error {
	for _, t := range triggers {
		kind := triggerKind(t)
		card, ok := assistantTriggers[kind]
		if !ok || !slices.Contains(r.wakes(), kind) {
			return fmt.Errorf("trigger %q is not one of its role's: %s", t, strings.Join(r.wakes(), ", "))
		}
		_, arg, _ := strings.Cut(t, ":")
		switch {
		case card.check != nil:
			if err := card.check(strings.TrimSpace(arg)); err != nil {
				return fmt.Errorf("trigger %q: %w", t, err)
			}
		case strings.Contains(t, ":"):
			return fmt.Errorf("trigger %q takes no argument", t)
		}
	}
	return nil
}

// check tells whether a role's card holds together: its powers, its
// defaults among them, its triggers among its wakes.
func (r assistantRole) check() error {
	if err := checkPowers(r.Powers); err != nil {
		return err
	}
	for _, p := range r.DefaultPowers {
		if !r.can(p) {
			return fmt.Errorf("default power %q is not one of its powers", p)
		}
	}
	if err := checkPowers(r.defaultPowers()); err != nil {
		return err
	}
	for _, w := range r.Wakes {
		if _, ok := assistantTriggers[w]; !ok {
			return fmt.Errorf("unknown trigger kind %q", w)
		}
	}
	if err := checkTriggers(r, r.Triggers); err != nil {
		return err
	}
	switch {
	case slices.Contains(r.Triggers, triggerConversation) && !r.can(powerReceivesConversation):
		return fmt.Errorf("the %s trigger needs %s", triggerConversation, powerReceivesConversation)
	case slices.Contains(r.Triggers, triggerClock) && !r.can(powerReceivesConversation):
		return fmt.Errorf("the %s trigger needs %s", triggerClock, powerReceivesConversation)
	}
	return nil
}

// assistantTrigger is a trigger's card: what it brings an assistant at
// idle, and where what the assistant says goes.
type assistantTrigger struct {
	check   func(arg string) error                                                    // its argument; nil: it takes none
	relay   func(c *core, a Assistant, t *TaskRow)                                    // its new events, out
	wrote   func(c *core, a Assistant, t *TaskRow, events bool, draft string)         // its device's report (Streams)
	deliver func(c *core, ctx context.Context, a Assistant, t *TaskRow) (bool, error) // what waits, in: true if a turn started
	during  func(c *core, ctx context.Context, a Assistant, t *TaskRow) error         // what waits while it works; nil: its idle has it
}

var assistantTriggers = map[string]assistantTrigger{}

// runAssistants keeps the assistants alive and feeds them, one turn at a time.
func (c *core) runAssistants(ctx context.Context, token string) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		c.tendAssistants(ctx, token)
		select {
		case <-ctx.Done():
		case <-c.inbox:
		case <-tick.C:
		}
	}
}

// tendAssistants is one pass of the controller over every assistant, and
// over the statuses of those that are gone.
func (c *core) tendAssistants(ctx context.Context, token string) {
	// Read each time: the workspace may give one another agent.
	m := c.conf()
	for _, n := range slices.Sorted(maps.Keys(m.Assistants)) {
		if err := c.tendAssistant(ctx, m.Assistants[n], token); err != nil {
			log.Printf("%s: %v", c.assistantLog(m.Assistants[n]), err)
			c.updateAssistant(n, func(st *AssistantStatus) { st.LastError = err.Error() })
		}
	}
	for _, n := range c.assistantStatusNames() {
		if _, ok := m.Assistants[n]; ok {
			continue
		}
		if id := c.assistantStatus(n).Task; id != "" {
			if t, err := c.store.task(id); err == nil && !finished(t.State) {
				if c.store.get("brain_stopped:"+id) == "" {
					log.Printf("assistants: %s was removed, stopping task %s", n, id)
					c.stopByBrain(ctx, id)
				}
				continue
			}
		}
		c.dropAssistantStatus(n)
	}
}

// assistantLog is how the log names an assistant: the brain as it always did.
func (c *core) assistantLog(a Assistant) string {
	if a.Role == assistantRoleBrain {
		return "brain"
	}
	return "assistant " + a.Name
}

func (c *core) tendAssistant(ctx context.Context, a Assistant, token string) error {
	r := assistantRoles[a.Role]
	st := c.assistantStatus(a.Name)
	var t *TaskRow
	if st.Task != "" {
		t, _ = c.store.task(st.Task)
	}
	if a.Disabled || r.off != nil && r.off(c) {
		if t != nil && !finished(t.State) && c.store.get("brain_stopped:"+t.ID) == "" {
			log.Printf("%s: disabled, stopping task %s", c.assistantLog(a), t.ID)
			return c.stopByBrain(ctx, t.ID)
		}
		return nil
	}
	if t == nil || finished(t.State) {
		return c.restartAssistant(ctx, a, r, st, t, token)
	}
	// Its device gone, or an always-on one free for it: it moves (placement.go).
	if c.moveResident(a, r, t) {
		return nil
	}
	c.followAssistant(a, st, t)
	switch t.State {
	case stateWaitingPermission:
		if r.permission == nil {
			return c.refuseAll(ctx, t)
		}
		return r.permission(c, ctx, a, t)
	case stateIdle:
		if stop, err := c.restartIfChanged(ctx, a, t); stop {
			return err
		}
		if stop, err := c.refreshIfOutgrown(ctx, a, r, t); stop {
			return err
		}
		return c.deliverAssistant(ctx, a, t)
	case stateRunning:
		for _, kind := range a.wakeKinds() {
			if h := assistantTriggers[kind].during; h != nil {
				if err := h(c, ctx, a, t); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// restartAssistant starts an assistant whose task is gone or ended, once
// its agent and the catalog are there, waiting between restarts: 5 s, then
// doubling up to 5 min.
func (c *core) restartAssistant(ctx context.Context, a Assistant, r assistantRole, st AssistantStatus, t *TaskRow, token string) error {
	if a.Agent == "" {
		return nil // no agent can run it yet: the workspace adds one
	}
	if c.catalogSettling() {
		return nil // its free reads are fixed when it starts: let the catalog list them first
	}
	if time.Now().Unix() < st.NextStart {
		return nil
	}
	if c.awaitAlwaysOn(a, r) {
		return nil // its home comes back: it starts there, its session resumed
	}
	fails := st.Failures
	if t != nil && t.State == stateFailed {
		fails++
	} else {
		fails = 0
	}
	delay := min(5*time.Second<<min(fails, 6), 5*time.Minute)
	c.updateAssistant(a.Name, func(st *AssistantStatus) {
		st.Failures, st.NextStart = fails, time.Now().Add(delay).Unix()
	})
	if fails == 3 && r.failing != nil {
		r.failing(c, a)
	}
	// A resume that keeps failing is dropped: better a fresh session than
	// none. A session that outgrew its bound is not resumed: its task was
	// stopped to start a fresh one (refreshIfOutgrown).
	resume := t != nil && fails < 2 && !st.Refresh
	return c.startAssistant(ctx, a, r, token, resume)
}

// awaitAlwaysOn tells whether a resident assistant not pinned to a device
// waits for its always-on device to come back (placement.go) before it starts.
func (c *core) awaitAlwaysOn(a Assistant, r assistantRole) bool {
	if a.Device != "" || !r.resident() {
		return false
	}
	_, agent, err := c.conf().agent(a.Agent)
	if err != nil {
		return false
	}
	p := c.taskPlacement(agent, nil)
	p.Resident = true
	return c.awaitedAlwaysOn(p) != ""
}

// followAssistant keeps up with a running assistant's task: its triggers'
// relays, its session, and its failures once a turn went through.
func (c *core) followAssistant(a Assistant, st AssistantStatus, t *TaskRow) {
	for _, kind := range a.wakeKinds() {
		if h := assistantTriggers[kind].relay; h != nil {
			h(c, a, t)
		}
	}
	c.noteSession(a, t)
	if t.SessionID != "" && t.SessionID != st.Session {
		c.updateAssistant(a.Name, func(st *AssistantStatus) { st.Session, st.SessionRuntime = t.SessionID, t.Runtime })
	}
	// Only a turn that went through clears the failures: an agent that
	// cannot start may still say it is idle before it exits.
	if t.State == stateIdle && c.assistantStatus(a.Name).Failures != 0 && c.lastTurnOK(t.ID) {
		c.updateAssistant(a.Name, func(st *AssistantStatus) { st.Failures, st.LastError = 0, "" })
	}
}

// restartIfChanged stops an idle assistant's task when its tools or its
// spec changed since it started (stop true), so that it starts again.
func (c *core) restartIfChanged(ctx context.Context, a Assistant, t *TaskRow) (stop bool, err error) {
	// Its agent lists its tools once: a tool added or changed since needs a
	// new one, on the same session, before it reads what is waiting.
	if h, was := c.assistantToolsHash(a), c.assistantStatus(a.Name).ToolsHash; h != "" && h != was {
		if was == "" { // started before it was kept
			c.updateAssistant(a.Name, func(st *AssistantStatus) { st.ToolsHash = h })
		} else {
			log.Printf("%s: its tools changed, restarting task %s", c.assistantLog(a), t.ID)
			return true, c.stopByBrain(ctx, t.ID)
		}
	}
	// Another agent, or the same one changed, or other instructions:
	// the next turn is the new spec's.
	if h, was := c.assistantSpecHash(a), c.assistantStatus(a.Name).SpecHash; h != was {
		if was == "" { // started before it was kept
			c.updateAssistant(a.Name, func(st *AssistantStatus) { st.SpecHash = h })
		} else {
			log.Printf("%s: its agent changed to %s, restarting task %s", c.assistantLog(a), a.Agent, t.ID)
			return true, c.stopByBrain(ctx, t.ID)
		}
	}
	// A new key for its account: the running task still holds the old one.
	if k, was := c.accountStamp(a.Agent), c.assistantStatus(a.Name).AccountStamp; k != was {
		if was == "" { // started before it was kept
			c.updateAssistant(a.Name, func(st *AssistantStatus) { st.AccountStamp = k })
		} else {
			log.Printf("%s: its account's key changed, restarting task %s", c.assistantLog(a), t.ID)
			return true, c.stopByBrain(ctx, t.ID)
		}
	}
	return false, nil
}

// deliverAssistant gives an idle assistant what its triggers have for it:
// one turn at a time.
func (c *core) deliverAssistant(ctx context.Context, a Assistant, t *TaskRow) error {
	for _, kind := range a.wakeKinds() {
		h := assistantTriggers[kind].deliver
		if h == nil {
			continue
		}
		started, err := h(c, ctx, a, t)
		if err != nil {
			return err
		}
		if started {
			c.updateAssistant(a.Name, func(st *AssistantStatus) { st.LastTurn = time.Now().Unix() })
			return nil
		}
	}
	return nil
}

// refuseAll answers an assistant without an approval path: no.
func (c *core) refuseAll(ctx context.Context, t *TaskRow) error {
	st, err := c.status(t.ID, 0)
	if err != nil {
		return err
	}
	for _, p := range st.PendingPermissions {
		pid := fmt.Sprint(p["id"])
		if c.store.answered(t.ID, pid) {
			continue
		}
		no := false
		if _, err := c.answer(ctx, t.ID, pid, "Un assistant n'utilise que ses outils MCP.", &no, byPolicy); err != nil {
			return err
		}
	}
	return nil
}

// startAssistant starts an assistant's task, resuming its previous session if asked.
func (c *core) startAssistant(ctx context.Context, a Assistant, r assistantRole, token string, resume bool) error {
	raw, err := a.standingPrompt()
	if err != nil {
		return fmt.Errorf("prompt: %w", err)
	}
	prompt := standingInstructions(raw, c.conf().User, a.displayName())
	// What its harness cannot do on the web, from its card (harnesses.go).
	if _, ag, err := c.conf().agent(a.Agent); err == nil && r.NoWebSearch != "" && !harnessOf(ag.Runtime).BuiltinWebSearch {
		prompt += "\n\n" + r.NoWebSearch + "\n"
	}
	if r.instructions != nil {
		prompt = r.instructions(c, a, prompt)
	}
	// Its catalog tools are not allowed in advance, but for its free reads,
	// added when its device fetches the task: the others go through its
	// approval path.
	var allowed []string
	if a.can(powerLaunchesTasks) {
		allowed = append(allowed, "mcp__"+selfServer)
	}
	allowed = append(allowed, r.AllowedTools...)
	profile := r.Profile
	if profile == "" {
		profile = "assistant-" + a.Name
	}
	// A stable profile on the device keeps the session's transcript between its tasks.
	// Its MCP servers carry tokens: they are added when its device fetches the task.
	extra := deviceTaskSpec{AppendSystemPrompt: prompt, AllowedTools: allowed, Profile: profile, NoAgentMemory: true}
	// Another harness cannot resume this one's session: the context pack
	// carries the conversation over instead (brain_context.go).
	_, agent, _ := c.conf().agent(a.Agent)
	st := c.assistantStatus(a.Name)
	if resume && !r.Fresh && st.Session != "" && st.SessionRuntime == agent.Runtime {
		if why := c.sessionWorn(r, st.Session); why != "" {
			log.Printf("%s: session %s not resumed (%s): a fresh one starts", c.assistantLog(a), st.Session, why)
		} else {
			extra.Resume = st.Session
		}
	}
	first := r.StartPrompt
	if r.firstPrompt != nil {
		first = r.firstPrompt(c, a, extra.Resume != "")
	}
	t, err := c.startTask(ctx, a.Role, runRequest{Prompt: first, Device: a.Device, Agent: a.Agent,
		Tools: c.conf().assistantTools(a)}, extra)
	if err != nil {
		return err
	}
	// Before its status names the new task: what its role carries over
	// from the previous one is read from it.
	if r.started != nil {
		r.started(c, a, t, extra.Resume != "")
	}
	tools := c.assistantToolsHash(a)
	if tools == "" {
		tools = "unready" // a server it reaches is down: restart once it is back
	}
	spec, account := c.assistantSpecHash(a), c.accountStamp(a.Agent)
	c.updateAssistant(a.Name, func(st *AssistantStatus) {
		st.Task, st.Agent, st.LastError = t.ID, t.Agent, ""
		st.ToolsHash, st.SpecHash, st.AccountStamp = tools, spec, account
		st.SeenSeq = 0
		st.Quiet = true          // until its first delivery
		st.Resume = extra.Resume // checked against the session it reports
		st.PackDue = false       // a fresh session has it in its first turn
		st.Refresh = false
	})
	log.Printf("%s: started task %s on %s (resume=%v)", c.assistantLog(a), t.ID, orStr(t.Device, "no device yet"), extra.Resume != "")
	return nil
}

// sessionWorn says why a session is not worth resuming under its role's
// bounds, from its last turn (whichever task ran it); "" to resume it.
func (c *core) sessionWorn(r assistantRole, session string) string {
	if r.SessionTokens == 0 && r.ResumeIdle == 0 {
		return ""
	}
	at, tokens, ok := c.store.lastSessionTurn(session)
	if !ok {
		return "" // no turn measured: nothing to go by
	}
	if r.SessionTokens > 0 && tokens > r.SessionTokens {
		return fmt.Sprintf("~%dk tokens per call", tokens/1000)
	}
	if idle := time.Since(at); r.ResumeIdle > 0 && idle > r.ResumeIdle && tokens > r.ResumeIdleFloor {
		return fmt.Sprintf("last turn %s ago", idle.Round(time.Minute))
	}
	return ""
}

// refreshIfOutgrown stops an idle assistant's task whose session outgrew
// its role's SessionTokens (stop true), so that a fresh session starts with
// its role's first turn: for the brain, the context pack. Each call of a
// running session reads its whole history again, which grows turn after
// turn; eriphe-core holds the conversation, the graph the state.
//
// What waits for it stays: this runs before the delivery, and on every
// tick until its task has stopped (the stop is the device's), so nothing
// is delivered to the session that ends; the waiting messages go to the
// fresh one at its first idle. Its cards are carried
// by the role's started hook (brainStarted). The fresh session is not the
// old one resumed: restartAssistant reads Refresh, never st.Session.
func (c *core) refreshIfOutgrown(ctx context.Context, a Assistant, r assistantRole, t *TaskRow) (stop bool, err error) {
	st := c.assistantStatus(a.Name)
	if !st.Refresh {
		// Its start turn not answered yet, or a delivery its device has
		// not taken: never cut what is in flight.
		if st.Quiet || c.hasUndelivered(t.ID) {
			return false, nil
		}
		why := c.sessionOutgrown(r, t.SessionID)
		if why == "" {
			return false, nil
		}
		log.Printf("%s: session %s outgrew its bound (%s): task %s stops, a fresh session starts", c.assistantLog(a), t.SessionID, why, t.ID)
		c.updateAssistant(a.Name, func(st *AssistantStatus) { st.Refresh = true })
	}
	if c.store.get("brain_stopped:"+t.ID) != "" {
		return true, nil // asked already: its device stops it
	}
	return true, c.stopByBrain(ctx, t.ID)
}

// sessionOutgrown says why a running session should start fresh, "" if it
// should not: its last turn's context per call is past its role's
// SessionTokens, and at least half of that bound is history, what a fresh
// session drops (a session that starts near the bound would otherwise
// start again after each turn). Only an exact measure counts
// (usage.context_tokens, Claude Code's last call): a sum over a turn's
// calls errs high, and would restart a session that is not large.
func (c *core) sessionOutgrown(r assistantRole, session string) string {
	if r.SessionTokens == 0 || session == "" {
		return ""
	}
	first, last, ok := c.store.sessionContext(session)
	if !ok || last <= r.SessionTokens || last-first < r.SessionTokens/2 {
		return ""
	}
	return fmt.Sprintf("~%dk tokens per call", last/1000)
}

// A resume can also fall through on the device, which then opens a new
// session (ACP, Codex) with the start prompt alone. eriphe-core sees it by
// the session the task reports: another than the one it asked for. The
// pack then goes with the next delivery.

// noteSession compares the session an assistant's task reports with the
// one it was started to resume.
func (c *core) noteSession(a Assistant, t *TaskRow) {
	want := c.assistantStatus(a.Name).Resume
	if t.SessionID == "" || want == "" {
		return
	}
	notResumed := t.SessionID != want
	c.updateAssistant(a.Name, func(st *AssistantStatus) {
		st.Resume = ""
		if notResumed {
			st.PackDue = true
		}
	})
	if notResumed {
		log.Printf("%s: session %s not resumed, %s is a new one: the context pack goes with the next delivery", c.assistantLog(a), want, t.SessionID)
	}
}

// assistantSpecHash fingerprints what an assistant's task was started on:
// its agent's name and spec, its instructions, its device and resources.
// Its tools are assistantToolsHash's.
func (c *core) assistantSpecHash(a Assistant) string {
	h := sha256.New()
	spec := []any{a.Agent, c.conf().Agents[a.Agent], a.Instructions, a.InstructionsFile, a.Device, a.Resources}
	// Its name is in its instructions: another restarts it. Eriphe, the
	// name it had before it could have another, keeps the fingerprint.
	if n := a.displayName(); a.Role == assistantRoleBrain && n != defaultDisplayName || a.Role != assistantRoleBrain && n != a.Name {
		spec = append(spec, n)
	}
	// Its powers are its own tools, which its agent lists once: other
	// powers restart it. None set keeps the fingerprint it had before.
	if len(a.Powers) > 0 {
		spec = append(spec, a.Powers)
	}
	json.NewEncoder(h).Encode(spec)
	return hex.EncodeToString(h.Sum(nil))
}

// accountStamp fingerprints the key of an agent's account: a key put in its
// place restarts the assistant, whose running task still holds the old one.
// Only a digest of it is kept, never the key.
func (c *core) accountStamp(agent string) string {
	p, ok := c.conf().Providers[c.conf().Agents[agent].Provider]
	if !ok || p.Secret == "" {
		return ""
	}
	v, err := readSecret(p.Secret)
	if err != nil {
		return "unreadable"
	}
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:8])
}

// standingInstructions are an assistant's instructions with the user's
// name for {{user}} and its own for {{name}}.
func standingInstructions(raw, user, name string) string {
	return strings.NewReplacer("{{user}}", user, "{{name}}", name).Replace(raw)
}

// assistantToolsHash fingerprints what an assistant's agent gets of the
// catalog: its grant, and the tools of the servers it reaches. It is ""
// while one of them is not ready, not to restart it for a passing outage,
// and while the catalog settles at start, when its grant is not whole yet.
func (c *core) assistantToolsHash(a Assistant) string {
	if c.catalogSettling() {
		return ""
	}
	grant := c.assistantGrant(a)
	h := sha256.New()
	json.NewEncoder(h).Encode(grant)
	if assistantRoles[a.Role].FreeReads {
		json.NewEncoder(h).Encode(c.brainFreeReads()) // allowed in advance when it starts
	} else if reads := c.freeReadsIn(grant); len(reads) > 0 {
		json.NewEncoder(h).Encode(reads)
	}
	for _, name := range grantServers(grant) {
		if _, ok := c.conf().Servers[name]; !ok {
			continue
		}
		u := c.pool.get(name)
		if u == nil {
			return ""
		}
		status, _, tools := u.snapshot()
		if status != statusReady {
			return ""
		}
		tools = slices.Clone(tools)
		slices.SortFunc(tools, func(a, b *mcp.Tool) int { return strings.Compare(a.Name, b.Name) })
		fmt.Fprintln(h, name)
		json.NewEncoder(h).Encode(tools)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// assistantGrant is what an assistant may use of the catalog: what its
// tools grant and, if its role reads freely, every tool that is not Never:
// the grid decides each of its calls. It is computed on each use: a tool
// the catalog lists later is in it at once, for the proxy.
func (c *core) assistantGrant(a Assistant) []string {
	out := c.conf().assistantTools(a)
	if !assistantRoles[a.Role].FreeReads {
		return out
	}
	for _, r := range c.lentTools() {
		if g := r.server + "." + globEscape(r.tool); !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	return out
}

// assistantToken is what an assistant calls eriphe-core's own MCP server
// with at self_url: derived from the API token, it opens /mcp and nothing
// else (main.go), so the assistant never holds the token that shares and
// browses folders, joins machines or changes assistants.
func assistantToken(token string) string {
	if token == "" {
		return ""
	}
	m := hmac.New(sha256.New, []byte(token))
	io.WriteString(m, "eriphe-core assistant mcp")
	return "eat_" + hex.EncodeToString(m.Sum(nil))
}

// assistantServers are an assistant's MCP servers, with their tokens:
// eriphe-core's own at self_url, if its role launches tasks, with the
// assistant's token. Without self_url,
// eriphe-core's own goes through the device (spec.Servers): the device reaches
// eriphe-core wherever it is, and the assistant holds no token.
func (c *core) assistantServers(a Assistant, r assistantRole) map[string]any {
	servers := map[string]any{}
	if a.can(powerLaunchesTasks) && a.SelfURL != "" {
		servers[selfServer] = map[string]any{
			"type": "http", "url": a.SelfURL, "headers": map[string]string{"Authorization": "Bearer " + assistantToken(c.token)},
			"alwaysLoad": true}
	}
	return servers
}

// reportingAssistant is the assistant whose current task id is.
func (c *core) reportingAssistant(id string) (Assistant, bool) {
	n := c.assistantOwning(id)
	if n == "" {
		return Assistant{}, false
	}
	a, ok := c.conf().Assistants[n]
	return a, ok
}

// fetchAssistant completes an assistant task's spec as its device fetches
// it, from its role's card.
func (c *core) fetchAssistant(t *TaskRow, spec *deviceTaskSpec) error {
	a, r, ok := c.assistantOf(t)
	if !ok {
		return nil
	}
	spec.SystemNetwork = r.Network
	spec.Stream = r.Streams
	spec.HarnessTools = slices.Clone(r.HarnessTools)
	// One memory: Eriphe's graph, not Claude Code's own.
	if spec.AgentEnv == nil {
		spec.AgentEnv = map[string]string{}
	}
	spec.AgentEnv["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] = "1"
	if v := harnessOf(t.Runtime).EffortEnv; r.Effort != "" && v != "" {
		spec.AgentEnv[v] = r.Effort
	}
	// Its free reads, as the catalog lists them now: allowed in advance,
	// they never wait for a permission. The device reads them when it starts.
	if r.FreeReads {
		spec.AllowedTools = append(append([]string(nil), spec.AllowedTools...), c.brainFreeReads()...)
	} else if reads := c.freeReadsIn(c.assistantGrant(a)); len(reads) > 0 {
		// Another's: the free reads among the tools lent to it.
		spec.AllowedTools = append(append([]string(nil), spec.AllowedTools...), reads...)
	}
	spec.MCPServers = c.assistantServers(a, r)
	if a.can(powerLaunchesTasks) && a.SelfURL == "" {
		spec.Servers = append(spec.Servers, selfServer) // relayed by its device
		// Its own tools, used nearly every turn and named by its concept
		// map: loaded upfront, never searched for first.
		spec.AlwaysLoad = append(spec.AlwaysLoad, selfServer)
	}
	if r.Server != "" {
		spec.Servers = append(spec.Servers, r.Server)
		spec.AlwaysLoad = append(spec.AlwaysLoad, r.Server)
	}
	return nil
}
