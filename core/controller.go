package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/Alexis-Marcel/eriphe-system/core/nodestore"
)

// core ties the modules together: the store, the devices, the scheduler, and
// the lifecycle: eriphe-core writes what each task should be, and its device
// makes it so and reports back (see lifecycle.go).
type core struct {
	base  *Config                // the configuration file, as loaded
	snap  atomic.Pointer[Config] // the file merged with the workspace's catalog (catalog.go)
	store *Store
	token string      // eriphe-core's own API token; the brain gets one derived from it, at self_url (assistantToken)
	self  *mcp.Server // eriphe-core's own MCP server, also relayed to the brain by its device
	pool  *pool       // the catalog's upstream sessions
	cimd  cimdCache   // which servers take Eriphe's published client only (cimd.go)

	researchWaits sync.Map // the web researches a call waits for (web_research.go)

	started time.Time // when this eriphe-core started (the brain waits for the catalog, brain.go)

	remote *remoteAccess // remote access over the tailnet (remote.go); nil in tests

	machines *machineCA // the machines' certificate authority (machine_tls.go); nil without one

	updates *updates // the latest versions on the registry (updates.go)

	intents    *intentStore // what is owed and to remind, in core.db (intentions.go)
	turn       brainTurn    // the brain's current turn (brain_turn.go)
	subjectsMu sync.Mutex   // the subjects' writes, one at a time (subjects.go)
	fluxTurn   fluxTurn     // what its end does in Flux (flux_turn.go)

	nodes *nodestore.Store // the graph's nodes (nodes.go); nil if they could not open
	steps stepStarts       // the tasks the step engine claimed, started once it lets go of stepMu (node_steps.go)

	relayMu sync.Mutex // one copy of the brain's output at a time (relayBrainOutput)
	// delivering: one delivery of the conversation at a time, and a
	// message withdrawn only between two (messages_waiting.go).
	delivering  sync.Mutex
	deliverRead func() // tests only: called while a delivery holds what it read
	// brainSeqOfTurn is the brain's last message of its current turn, for
	// the cards it proposes after it (convo_cards.go); held by relayMu.
	brainSeqOfTurn int
	draft          brainDraft // the brain's message being written (brain_draft.go)

	placing  sync.Mutex // one pass at a time over the tasks waiting for a device
	failedOn sync.Map   // service name → its avoidance: the device it kept failing on, for a while (service_avoid.go)

	syncLinks syncLinks // the Syncthing connections joined between machines (sync_relay.go)
	// syncMu: one pass at a time over the copies' plans; syncPushed, the
	// plan each device last took, by name (folder_copies.go).
	syncMu     sync.Mutex
	syncPushed sync.Map

	signIns signInFlows     // sign-ins in progress (oauth_client.go)
	conns   connectionWatch // the connections' changes and checks (connections.go)
	connTok connTokens      // the tokens minted from connections (connection_tokens.go)

	push        *pusher          // notifications on the user's devices (push.go); nil without the workspace
	notifyClock func() time.Time // the time of notify's decisions (notify.go); nil: now
	botsMu      sync.Mutex
	bots        map[string]*botChannel // the bot channels at work, by id (bot_channel.go); none without the workspace
	obs         observations           // the machines' locked, idle, do not disturb, in memory only (observe.go)
	events      eventBus               // the event journal's subscribers (event_journal.go)
	told        monitorsTold           // what the servers said of the resources the monitors read (monitors_told.go)
	skillRuns   skillRunner            // the triggered skills (skill_runs.go)
	out         channelOut             // what goes out through the channels the user added (channel_out.go)
	routeMu     sync.Mutex             // one escalation pass at a time (route_send.go)
	props       proposalFeed           // the proposals that moved, for the workspace (card_moves.go)
	yeses       sync.WaitGroup         // the calls a card's yes runs, and the archives, under way (runApprovedCall, archiveApproved)
	reviewing   sync.WaitGroup         // « Outils à revoir » written again, under way (toolsMoved)
	glances     sync.Map               // node id → its glance as the graph shows it, nil for none (node_glance.go)
	actAuthors  sync.Map               // a node's do: line → who wrote it, as known through a version (page_acts.go)
	actMu       sync.Mutex             // one yes on a do: at a time (page_acts.go)
	listen      listenQueue            // the events a page's lines follow, the nodes changed (node_listen.go)
	graph       graphFeed              // what changes on the graph, for the workspace (graph_feed.go)

	appClients // the clients of the providers that mint tokens (github_app.go)
	// minters are the providers whose connections core mints tokens for,
	// by name (connections.go).
	minters map[string]tokenMinter
	tokens  tokenCache // tokens minted for tasks, while they last (repo_lend.go)

	catalogMu sync.Mutex // one change of the catalog at a time
	dyn       dynamicCatalog
	skipped   map[string]string // workspace entries left out at start, and why

	mu      sync.Mutex
	devices map[string]*deviceClient // by name, created when first needed
	rev     int64                    // bumped whenever an assignment or an inbox changes
	changed chan struct{}            // closed and replaced on every bump
	inbox   chan struct{}            // pinged when an assistant has something to read
	asst    assistantStatuses        // what the assistant controller keeps (assistants.go)
}

func newCore(cfg *Config, store *Store) *core {
	c := &core{base: cfg, store: store, devices: map[string]*deviceClient{}, started: time.Now(),
		rev: time.Now().UnixNano(), changed: make(chan struct{}), inbox: make(chan struct{}, 1),
		updates: newUpdates(registryURL)}
	c.dyn, c.skipped = loadCatalog(cfg, store)
	m := mergeCatalog(cfg, c.dyn)
	if err := m.validateLoading(); err != nil {
		// The file alone was checked when loaded: keep it as it is.
		log.Printf("catalog: %v", err)
		c.dyn, m = newDynamic(), mergeCatalog(cfg, newDynamic())
		m.validate()
	}
	c.snap.Store(m)
	c.intents = c.newIntents()
	setAssistantName(m.assistantName())
	c.noteFirstRun(m)
	c.loadAssistants()
	c.turn.load(store.get("brain_turn"))
	c.turn.keep = func(st brainTurnState) {
		raw, _ := json.Marshal(st)
		store.set("brain_turn", string(raw))
	}
	c.pool = newPool(store, m.Servers)
	c.loadDeclaredProviders()  // the providers the user declared (signin_declared.go)
	store.convertOAuthTokens() // a server's token kept in the store, from before: to the vault (oauth.go)
	c.minters = map[string]tokenMinter{}
	for _, start := range providerStarts {
		start(c)
	}
	c.pool.connToken = c.connectionToken // a tool on a connection that mints its tokens
	c.pool.connRefused = c.connectionRefused
	c.pool.authHold = c.connectionHold // an account to connect again (connections.go)
	c.pool.toolsListed = c.toolsMoved
	c.pool.resourceUpdated = c.monitorResourceUpdated // a monitor's resource changed (monitors_told.go)
	c.provideFolders()                                // the user's folders, a tool like any other (folder_tools.go)
	c.provideReview()                                 // the changes of the catalog's tools, to review (tool_review.go)
	// Local servers are services, reached on their device.
	c.pool.dialLocal = func(ctx context.Context, name string, _ json.RawMessage) (mcp.Transport, error) {
		return c.dialService(ctx, name)
	}
	return c
}

func (c *core) device(name string) *deviceClient {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.devices[name]
	if n == nil {
		n = newDeviceClient(name)
		c.devices[name] = n
	}
	return n
}

// run starts the device status controller.
func (c *core) run(ctx context.Context) {
	c.checkDevices(ctx)
	go func() {
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				c.checkDevices(ctx)
			}
		}
	}()
}

func (c *core) checkDevices(ctx context.Context) {
	devices, err := c.store.devices()
	if err != nil {
		log.Printf("store: %v", err)
		return
	}
	for _, row := range devices {
		c.refreshDevice(ctx, c.device(row.Name))
	}
	c.syncAll(ctx) // the copies' plans (folder_copies.go)
	if devices, err = c.store.devices(); err == nil {
		c.resolveUpdates(devices) // machine_updates.go
		c.autoTLSOnly(devices)    // machine_tls.go
	}
	c.followUpdates()
	c.autoUpdates(time.Now())
	c.replaceStranded()               // placement.go
	c.harnessTick(time.Now())         // retries due, time budgets (task_retry.go)
	c.researchTick(time.Now())        // the web researches that run for too long (web_research.go)
	c.restTick(time.Now())            // the tasks at rest (task_rest.go)
	c.tellLongWork(time.Now())        // the tasks at work for hours (task_rest.go)
	c.stepsTick()                     // the steps of the graph's works (node_steps.go)
	c.judgeCardPushes(time.Now())     // how the cards pushed were used (card_use.go)
	c.placeServices()                 // also when no device answers: a device gone too long loses its services
	c.connectionTick(ctx, time.Now()) // the connections' tokens, now and then (connections.go)
}

// refreshDevice records whether a device answers, and what it offers. A device
// that answers may be the one a waiting task needs. It runs when a device
// connects and every 15 seconds.
func (c *core) refreshDevice(ctx context.Context, n *deviceClient) {
	var info json.RawMessage
	err := errOffline
	if n.connected() {
		info, err = n.info(ctx, deviceContextLevel) // locked, idle, do not disturb (route_signals.go)
	}
	if err == nil {
		// The folders shared or unshared there, and those eriphe-core took
		// off or lowered, told again (folders.go).
		var after deviceInfo
		before := c.store.lastInfo(n.name)
		json.Unmarshal(info, &after)
		c.noteShared(n.name, before, after)
		c.unshareOn(ctx, n, after)
		c.lowerOn(ctx, n, after)
	}
	if err == nil {
		info = c.takeIdle(n.name, info, time.Now()) // in memory only (route_signals.go)
	} else {
		c.obs.forget(n.name) // a device gone says nothing more
	}
	if err := c.store.setDeviceStatus(n.name, err == nil, info); err != nil {
		log.Printf("store: %v", err)
		return
	}
	if err == nil {
		c.placePending()
		c.placeServices()
	}
}

// placePending schedules again the tasks waiting for a device, and wakes the
// devices that get one.
func (c *core) placePending() {
	c.placing.Lock()
	defer c.placing.Unlock()
	tasks, err := c.store.unassigned()
	if err != nil || len(tasks) == 0 {
		return
	}
	devices, err := c.store.devices()
	if err != nil {
		log.Printf("store: %v", err)
		return
	}
	placed := false
	for _, t := range tasks {
		p, err := c.placementOf(t) // placement.go
		if err == nil {
			var name string
			ready := c.schedulable(devices)
			name, err = schedule(ready, "", p, c.store.activeCount)
			if err == nil {
				if ok, _ := c.store.assign(t.ID, name); ok {
					log.Printf("task %s placed on %s", t.ID, name)
					noteFallback(t.ID, t.Kind, name, ready, p)
					c.logPlaced(t, name)
					placed = true
				}
				continue
			}
		}
		var waiting *waitingError
		if errors.As(err, &waiting) {
			c.wakeFor(t, waiting.offline) // one it waits for, if it may be woken (wake.go)
			if waiting.reason != t.PendingReason {
				c.store.updateTask(t.ID, map[string]any{"pending_reason": waiting.reason})
			}
			continue
		}
		// No device could ever run it now (forgotten, or the agent changed).
		log.Printf("task %s fails: %v", t.ID, err)
		c.store.updateTask(t.ID, map[string]any{"state": stateFailed, "pending_reason": err.Error()})
		c.notifyBrain(t.ID, stateFailed)
	}
	if placed {
		c.bump()
	}
}

func newTaskID() string {
	b := make([]byte, 4)
	rand.Read(b)
	return "t-" + hex.EncodeToString(b)
}

// title is what the user reads for a task: the one given, or its contract's
// objective. Without either, its prompt's first line (TaskRow.label).
func (r runRequest) title() string {
	title := oneLine(r.Title)
	if title == "" && r.Contract != nil {
		title = oneLine(r.Contract.Objective)
	}
	return truncate(title, taskTitleMax)
}

// runRequest is a task to start, as code asks for it: the brain's launch
// (launchRequest, task_launch.go), a skill's run, a step, an assistant.
type runRequest struct {
	Title     string
	Prompt    string // what the agent must do
	Resources []ResourceRef
	Agent     string // empty for the default
	Device    string // empty: the scheduler chooses
	Node      string // the node it works under
	// Contract: what must be true at the end, for a task that changes
	// something (contract.go); none for a search or a read.
	Contract *taskContract

	// Tools is an assistant's grant, never a brain's call.
	Tools []string

	// about: what it is about (about.go), set by code: the node it works
	// under, a skill's alias.
	about string

	// askStart: what the task will need of the user's is asked at launch,
	// on a card, and the task waits for the answer (task_start.go).
	askStart bool
	// web: a web research: the Internet and its prompt, no node (task_wall.go).
	web bool
	// Permissions are the tools On approval it may use freely until it ends,
	// as "server.tool account" (permissions.go): asked with its start, but
	// those its launcher holds.
	Permissions []string
	// approved are those the user approved with the skill it follows: given
	// without a card.
	approved []string
	// launcher: the task that launched it; what it holds goes on without a
	// card.
	launcher string
	// inNode: the node it works in, not a node of its own: the node the
	// brain names (node_turn.go), a step's node (node_steps.go), a
	// skill's run's home node (skill_runs.go).
	inNode string
	// origin: who wanted it, when its starter knows (a skill's run);
	// else the brain's turn, or the node it works for (node_origin.go).
	origin *nodefile.Origin
	// byBrain: the brain started it in its turn (run_task), so the start's
	// card goes with its message; any other start shows its card at once
	// (task_start.go).
	byBrain bool
	// method: the skill the brain launched it with, after what it is asked
	// (task_launch.go); in the device's spec only, never in tasks.prompt.
	method string
	// skill: the skill it follows, the brain's run_task's or a skill's
	// run: it may propose a new version of that one (skill_propose.go).
	skill string
	// makeSkills: the brain launched it to write skills and monitors
	// (skill_maker.go).
	makeSkills bool
	// lead: it leads its node's work (task_lead.go).
	lead bool
}

// workerVoice is a worker's standing instruction: its last message reaches
// the user through the assistant they named, so it speaks like it, in the
// user's language (user_lang.go).
func workerVoice(name, lang string) string {
	return "Your final message is relayed to the user as " + name + "'s. Write it, and anything else the user reads, " + userLangEN(lang) +
		", whatever the language of your instructions. Keep that message concise: the result, without preamble. The work itself is never cut short: as thorough as what is asked deserves, seen through to the end.\n\n" + receiptInstruction
}

// sharesCache: the workers that only download, from known sources (task_wall.go),
// share their device's cache; the others (the brain, the assistants, what is
// on the Internet) get one of their own, where what they leave reaches no
// worker.
func (c *core) sharesCache(t *TaskRow) bool { return c.offline(t) }

// runTask schedules a worker task, sends it to its device and starts following it.
func (c *core) runTask(ctx context.Context, r runRequest) (*TaskRow, error) {
	voice := workerVoice(c.conf().assistantName(), c.userLang())
	if r.lead {
		voice = leadVoice(c.conf().User, c.conf().assistantName(), c.userLang())
	}
	return c.startTask(ctx, "worker", r, deviceTaskSpec{AppendSystemPrompt: voice})
}

// startTask is runTask for any kind of task; extra carries the fields only
// the brain uses (MCP servers, system prompt, allowed tools, resume).
func (c *core) startTask(ctx context.Context, kind string, r runRequest, extra deviceTaskSpec) (*TaskRow, error) {
	if r.Prompt == "" {
		return nil, errors.New("prompt is required")
	}
	if r.Contract != nil {
		if kind != "worker" {
			return nil, errors.New("only a worker task takes a contract")
		}
		if err := r.Contract.normalize(); err != nil { // contract.go
			return nil, err
		}
	}
	about, err := c.aboutIs(r.about)
	if err != nil {
		return nil, fmt.Errorf("about: %w", err)
	}
	if r.Node != "" && kind != "worker" {
		return nil, errors.New("only a worker task works in a node")
	}
	if err := c.nodeParent(r.Node); err != nil { // task_node.go
		return nil, err
	}
	agentName, agent, err := c.conf().agent(r.Agent)
	if err != nil {
		return nil, err
	}
	devices, err := c.store.devices()
	if err != nil {
		return nil, err
	}
	lent, err := c.resolveRequest(r) // resources.go
	if err != nil {
		return nil, err
	}
	folders := lent.Folders
	if r.Contract != nil {
		// Its checks name only what the task is lent (contract.go).
		if err := r.Contract.checkLent(lent.Repo != nil, folderNames(folders)); err != nil {
			return nil, err
		}
	}
	if r.Device != "" && c.store.deviceSuspended(r.Device) {
		return nil, suspendedError(r.Device) // device_access.go
	}
	if len(folders) > 0 && r.Device != "" && !slices.Contains(c.folderHolders(folders), r.Device) {
		return nil, fmt.Errorf("the folders %s are not on %s, nor copied there: leave device empty", strings.Join(folderNames(folders), ", "), r.Device)
	}
	// No online device may fit yet: the task then waits, without a device, for
	// one that would (see placePending). An assistant someone waits on
	// lives on an always-on device (placement.go).
	p := c.taskPlacement(agent, folders)
	p.Resident = residentKind(kind) || r.lead // someone waits on it
	ready := c.schedulable(devices)
	name, err := schedule(ready, r.Device, p, c.store.activeCount)
	var waiting *waitingError
	if errors.As(err, &waiting) {
		name, err = "", nil
	}
	// Given a device that is off, which Eriphe may wake and which could run
	// it: the task waits there, and it is woken (wake.go).
	if err != nil && r.Device != "" {
		if i := slices.IndexFunc(ready, func(n DeviceRow) bool { return n.Name == r.Device }); i >= 0 && p.fits(ready[i]) && c.wakeable(ready[i]) {
			name, err = r.Device, nil
			waiting = &waitingError{fmt.Sprintf("waiting for device %s, which is off: waking it", r.Device), []string{r.Device}}
		}
	}
	if err != nil {
		return nil, err
	}
	grant := lent.Grant
	if len(grant) > 0 && !harnessOf(agent.Runtime).MCP {
		return nil, fmt.Errorf("agent %s runs %s: catalog tools need a runtime that takes MCP servers", agentName, agent.Runtime)
	}
	// The credentials are checked now, but only read again when the device fetches the task.
	agentEnv, err := c.lend(agentName)
	if err != nil {
		return nil, err
	}
	if err := c.checkAgentEnv(lent.List, agentEnv); err != nil {
		return nil, err
	}
	// The device still gets the spec fields of before, derived from the resources.
	var dir, repo, base, branch string
	if lent.Repo != nil {
		dir, repo, base, branch = lent.Repo.Dir, lent.Repo.Ref, lent.Repo.Base, lent.Repo.Branch
	}
	where := dir
	if repo != "" {
		where = repo
		if branch != "" {
			where += "@" + branch
		}
	}
	var needs []startNeed
	if kind == "worker" && r.askStart {
		needs = append(c.startNeeds(lent.List), c.accessStartNeeds(lent.List)...) // task_start.go
		needs = append(needs, c.folderNeeds(lent.List)...)                        // folder_values.go
		needs = append(needs, c.skillsNeeds(ctx, lent.Repo)...)                   // repo_skills.go
		if ch := c.turnGuest(); r.byBrain && ch != "" {
			needs = append(needs, startNeed{Guest: ch, Reason: guestReason})
		}
	}
	permissions, err := c.permissionNeeds(r.Permissions)
	if err != nil {
		return nil, err
	}
	for _, n := range permissions {
		needs = append(needs, startNeed{Server: n.Server, Category: n.Category, Account: n.Account, Tool: n.Tool,
			Title: c.toolTitle(claudeToolName(n.Server, n.Tool)), Reason: n.Category + " on approval"})
	}
	t := &TaskRow{ID: newTaskID(), Device: name, Agent: agentName, Runtime: agent.Runtime, Model: agent.Model, About: about,
		Dir: where, Title: r.title(), Prompt: r.Prompt, State: statePending,
		Kind: kind, Tools: strings.Join(grant, ","), Folders: lent.folderNames(), Resources: lent.List, Pinned: r.Device != ""}
	if waiting != nil {
		t.PendingReason = waiting.reason
	}
	if len(r.approved) > 0 {
		given, err := c.permissionNeeds(r.approved)
		if err != nil {
			return nil, err
		}
		for _, n := range given {
			c.store.keepGrant(t.ID, n, byUser, "approuvé avec le skill "+r.skill)
		}
		needs = slices.DeleteFunc(needs, func(n startNeed) bool { return n.Server != "" && slices.Contains(given, n.need()) })
	}
	if kind == "worker" && r.launcher != "" {
		c.store.set(launcherKey(t.ID), r.launcher)
		needs = c.handOn(c.launcher(r.launcher), t.ID, needs)
	}
	if len(needs) > 0 {
		t.Desired, t.PendingReason = desiredHeld, "waits for "+c.conf().User+"'s approval to start, asked on a card in the conversation"
	}
	if r.web {
		c.store.set(taskWebKey(t.ID), "1") // before its device may fetch it
	} else if kind == "worker" {
		if err := c.openTaskNode(t, r); err != nil { // task_node.go
			return nil, err
		}
	}
	if err := c.store.insertTask(t); err != nil {
		return nil, err
	}
	c.nodeMoved(c.taskNode(t.ID), false) // it works in it, or waits for its start (node_status.go)
	if r.Contract != nil {
		if err := c.store.setContract(t.ID, r.Contract); err != nil {
			return nil, err
		}
	}
	if waiting != nil && name != "" && t.Desired != desiredHeld {
		c.wakeFor(t, waiting.offline) // else once the user says yes (task_start.go)
	}
	if name != "" {
		c.logPlaced(t, name) // its access log (device_access.go)
		if r.Device == "" {
			noteFallback(t.ID, kind, name, ready, p)
		}
	}
	spec := extra
	spec.Runtime, spec.Prompt, spec.Dir, spec.Model = agent.Runtime, r.Prompt, dir, agent.Model
	if r.method != "" {
		spec.Prompt += "\n\n" + r.method
	}
	spec.Repo, spec.Ref, spec.Branch, spec.Image = repo, base, branch, agent.Image
	spec.Command = agent.Command
	spec.RepoSkills = c.repoSkills(ctx, lent.Repo)
	spec.Untrusted = !c.sharesCache(t)
	spec.AgentEnv, spec.MCPServers, spec.Servers, spec.AlwaysLoad = nil, nil, nil, nil // added when the device fetches the task
	spec.Folders = nil                                                                 // the same
	if kind == "worker" {
		// The skill it follows: a tool of its eriphe-nodes proposes a
		// version of it (skill_propose.go).
		if r.skill != "" {
			c.store.set(taskSkillKey(t.ID), r.skill)
		}
		// Launched to make skills: their tools too (skill_maker.go).
		if r.makeSkills && r.byBrain {
			c.store.set(taskMakesSkillsKey(t.ID), "1")
		}
		if c.taskNode(t.ID) != "" {
			spec.AppendSystemPrompt += "\n\n" + nodesInstruction // task_nodes.go
			switch c.taskWall(t) {                               // task_wall.go
			case wallInside:
				spec.AppendSystemPrompt += "\n\n" + insideInstruction
			case wallCode:
				spec.AppendSystemPrompt += "\n\n" + codeInstruction
			}
			if r.skill != "" {
				spec.AppendSystemPrompt += "\n\n" + skillProposeInstruction
			}
			if r.makeSkills && r.byBrain {
				spec.AppendSystemPrompt += "\n\n" + skillMakerInstruction
			}
		}
	}
	if len(folders) > 0 {
		spec.AppendSystemPrompt = strings.TrimSpace(spec.AppendSystemPrompt + "\n\n" + folderInstructions(folders))
	}
	if s := c.accessInstructions(lent.List); s != "" {
		spec.AppendSystemPrompt = strings.TrimSpace(spec.AppendSystemPrompt + "\n\n" + s)
	}
	if r.Contract != nil {
		spec.AppendSystemPrompt = strings.TrimSpace(spec.AppendSystemPrompt + "\n\n" + r.Contract.instruction())
		spec.Checks, spec.CheckRounds = r.Contract.Checks, r.Contract.attempts()
	}
	if kind == "worker" && !r.web {
		c.lendSkills(&spec) // skills_tasks.go
		// Its node's place in the graph, after what it is asked
		// (task_surroundings.go); in a node of its own, beside the node it
		// works for too.
		node := c.taskNode(t.ID)
		if around := c.surroundings(node, r.inNode == ""); around != "" {
			spec.Prompt += "\n\n" + around
		}
		// What is known of what it is about (about_card.go), without the
		// line of a node its surroundings give.
		if card := c.startCard(about, placeTask, t.ID, c.aroundHolds(node, about)); card != "" {
			spec.Prompt += "\n\n" + card
		}
	}
	if kind == "worker" && !harnessOf(agent.Runtime).takesSystemPrompt() {
		// It takes no system prompt: it reads it first.
		spec.Prompt = spec.AppendSystemPrompt + "\n\n" + spec.Prompt
		spec.AppendSystemPrompt = ""
	}
	if len(needs) == 0 {
		c.store.updateTask(t.ID, map[string]any{"desired": desiredRunning})
	}
	if err := c.store.setSpec(t.ID, spec); err != nil {
		return nil, err
	}
	if len(needs) > 0 {
		if err := c.holdTask(t, needs, r.byBrain); err != nil {
			return nil, err
		}
	}
	c.bump()
	return c.store.task(t.ID)
}

// status summarises a task for the brain: its state, the agent's last
// words, and what it waits for, if anything.
type taskStatus struct {
	Task *TaskRow `json:"task"`
	// PendingPermission is the oldest permission still waiting for an answer;
	// PendingPermissions are all of them: an agent can ask for several at once.
	PendingPermission  map[string]any   `json:"pending_permission,omitempty"`
	PendingPermissions []map[string]any `json:"pending_permissions,omitempty"`
	LastText           string           `json:"last_text,omitempty"`
	AuthError          bool             `json:"auth_error,omitempty"`
	// Receipt is its last turn's receipt, as eriphe-core checked it (receipt.go).
	Receipt *checkedReceipt `json:"receipt,omitempty"`
	// Contract is what it was asked to make true (contract.go).
	Contract *taskContract `json:"contract,omitempty"`
	Recent   []EventRow    `json:"recent"`
}

func (c *core) status(id string, n int) (*taskStatus, error) {
	t, err := c.store.task(id)
	if err != nil {
		return nil, err
	}
	events, err := c.store.events(id, 200)
	if err != nil {
		return nil, err
	}
	st := &taskStatus{Task: t}
	answered := map[string]bool{}
	for _, e := range events {
		switch e.Type {
		case "permission_answer":
			answered[fmt.Sprint(e.Data["id"])] = true
		case "text":
			// Shown without its receipt (receipt.go); a message that was
			// only one leaves the one before.
			text, _ := e.Data["text"].(string)
			if t.Kind != "worker" {
				st.LastText = text
			} else if s := stripReceipt(text); s != "" || text == "" {
				st.LastText = s
			}
		case "turn_end":
			if b, _ := e.Data["auth_error"].(bool); b {
				st.AuthError = true
			}
		}
	}
	// An older device reported a task running again once one of its
	// requests made at once was answered: the others of its turn are still
	// pending.
	if t.State == stateWaitingPermission || t.State == stateRunning {
		for _, e := range events {
			pid := fmt.Sprint(e.Data["id"])
			switch {
			case e.Type == "turn_end":
				st.PendingPermissions = nil // a turn's end leaves none waiting
			case e.Type == "permission" && !answered[pid] && !c.store.answered(id, pid):
				st.PendingPermissions = append(st.PendingPermissions, e.Data)
			}
		}
		if len(st.PendingPermissions) > 0 {
			st.PendingPermission = st.PendingPermissions[0]
		}
	}
	if t.Kind == "worker" {
		st.Receipt = crossCheck(events)
		st.Contract = c.store.contract(id)
	}
	st.Recent = events[max(0, len(events)-n):]
	return st, nil
}

// answer replies to what a task waits for: a pending permission (allow or
// deny, with an optional message) or the agent's question (a new turn). The
// answer goes to the task's inbox, which its device delivers. permission names
// the request answered; it may be empty when only one is pending. by says
// who answers: the policy or the user, never the brain, which only replies.
func (c *core) answer(ctx context.Context, id, permission, reply string, allow *bool, by string) (string, error) {
	st, err := c.status(id, 0)
	if err != nil {
		return "", err
	}
	if len(st.PendingPermissions) > 0 || permission != "" {
		if by == byBrain {
			return "", fmt.Errorf("a permission is never yours to answer: it is %s's, on a card", c.conf().User)
		}
		var p map[string]any
		for _, q := range st.PendingPermissions {
			if permission == "" || fmt.Sprint(q["id"]) == permission {
				p = q
				break
			}
		}
		switch {
		case p == nil && c.store.answered(id, permission):
			return "", errors.New("this permission is already answered")
		case p == nil:
			return "", fmt.Errorf("the task has no pending permission %q", permission)
		case permission == "" && len(st.PendingPermissions) > 1:
			raw, _ := json.Marshal(st.PendingPermissions)
			return "", fmt.Errorf("the task waits for several permissions: answer each with its permission_id: %s", raw)
		case allow == nil:
			raw, _ := json.Marshal(p)
			return "", fmt.Errorf("the task waits for a permission, set allow: %s", raw)
		}
		pid := fmt.Sprint(p["id"])
		if reason := c.store.userOnly(id, pid); reason != "" && by != byUser {
			return "", fmt.Errorf("this permission is %s's decision alone (%s): relay it, do not answer it", c.conf().User, reason)
		}
		if err := c.store.addInbox(id, "permission", map[string]any{"id": pid, "allow": *allow, "message": reply, "by": by}); err != nil {
			return "", err
		}
		tool := fmt.Sprint(p["tool_name"])
		input, _ := p["input"].(map[string]any)
		decision := decideDeny
		if *allow {
			decision = decideAllow
		}
		c.store.recordDecision(id, pid, tool, input, decision, by, reply)
		c.bump()
		if *allow {
			return "permission granted", nil
		}
		return "permission denied", nil
	}
	if st.Task.State != stateIdle {
		return "", fmt.Errorf("the task is %s: nothing to answer yet", st.Task.State)
	}
	if reply == "" {
		return "", errors.New("reply is required")
	}
	if err := c.turnsLeft(id); err != nil { // its budget (task_retry.go)
		return "", err
	}
	if err := c.store.addInbox(id, "message", map[string]any{"text": reply}); err != nil {
		return "", err
	}
	// Running until the device says otherwise, so the same turn is not answered twice.
	c.store.updateTask(id, map[string]any{"state": stateRunning})
	c.bump()
	return "message sent", nil
}

// stop asks for a task to stop; a task its device never picked up, or that
// still waits for a device, stops at once.
func (c *core) stop(ctx context.Context, id string) error {
	t, err := c.store.task(id)
	if err != nil {
		return err
	}
	fields := map[string]any{"desired": desiredStopped}
	if t.State == statePending {
		fields["state"] = stateStopped
	}
	if err := c.store.updateTask(id, fields); err != nil {
		return err
	}
	c.stopResearches(ctx, id) // web_research.go
	if t.State == statePending {
		c.taskNodeMoved(id, stateStopped) // a held start's card goes with it (node_status.go)
	}
	c.bump()
	return nil
}

// stopByBrain is stop for the brain, which is not told of the end it asked
// for; the assistant controller stops its own tasks with it too.
func (c *core) stopByBrain(ctx context.Context, id string) error {
	if err := c.stop(ctx, id); err != nil {
		return err
	}
	return c.store.set("brain_stopped:"+id, "1")
}

// waitForChange returns once the task has moved (new events) and needs an
// answer (waiting for a permission, or idle after its turn) or has ended,
// or after d.
func (c *core) waitForChange(ctx context.Context, id string, d time.Duration) {
	start, err := c.store.task(id)
	if err != nil {
		return
	}
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		t, err := c.store.task(id)
		if err != nil || finished(t.State) {
			return
		}
		moved := t.LastSeq > start.LastSeq
		if moved && (t.State == stateIdle || t.State == stateWaitingPermission) {
			return
		}
		time.Sleep(time.Second)
	}
}
