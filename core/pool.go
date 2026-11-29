package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The upstream pool keeps one MCP session per catalog server, like a
// controller: it connects, lists the server's tools (and its resources, which
// monitors may read) and keeps them cached
// (refreshed on tools/list_changed), and reconnects with backoff when the
// session drops. It subscribes to the resources it is asked to follow, on
// each new session (pool_follow.go). Tasks' calls go through these sessions (proxy.go).

const (
	statusConnecting = "connecting"
	statusReady      = "ready"
	statusNeedsAuth  = "needs_auth" // OAuth: `eriphe connect <name>`
	statusError      = "error"
)

var errLocalUnsupported = errors.New("local servers are not supported yet")

type pool struct {
	store *Store
	// dial opens the transport to a server: remote ones over streamable
	// HTTP, local ones through dialLocal. Tests replace it.
	dial func(ctx context.Context, u *upstream) (mcp.Transport, error)
	// dialLocal reaches a local server (run), which a device runs as a
	// service. Until services exist, local servers are not supported.
	dialLocal func(ctx context.Context, name string, run json.RawMessage) (mcp.Transport, error)
	// http is the client for remote servers and their authorization servers.
	http *http.Client
	// connToken is a short token of a connection for a server on it,
	// minted by its provider (connections.go), all its rights or reading
	// only; connRefused drops it once the server refuses it (401): the next
	// call mints a new one.
	connToken   func(ctx context.Context, id string, readOnly bool) (string, error)
	connRefused func(id string, readOnly bool)
	// authHold tells a server that waits for the user to connect an account
	// again (a connection its provider refused, connections.go): why, and where the
	// user does it; "" when it does not wait.
	authHold func(name string) (why, where string)
	// resourceUpdated is told when a server says one of the resources
	// followed changed (pool_follow.go); it must return fast.
	resourceUpdated func(server, uri string)
	// toolsListed is told when what a server lists, lent or held, changed
	// (tool_pins.go listingSig); it must return fast.
	toolsListed func(server string)
	// trusted tells a server the user trusts (tool_trust.go): its reads of
	// the open web are free like its others (access.go).
	trusted func(server string) bool

	mu      sync.Mutex
	ctx     context.Context // set by run; servers added later start in it
	ups     map[string]*upstream
	pending map[string]*pendingServer // OAuth servers being authorized before they are saved (pending.go)
	// running counts the controllers started; wait waits for them to end.
	running sync.WaitGroup
}

// upstream is one catalog server and its session.
type upstream struct {
	p    *pool
	name string
	srv  Server

	mu         sync.Mutex
	status     string
	err        string
	session    *mcp.ClientSession
	tools      []*mcp.Tool
	unaccepted []*mcp.Tool // tools listed with a definition the user has not accepted (tool_pins.go)
	resources  []string    // its resources' URIs, which a monitor may read (monitors.go)
	followed   []string    // the resources eriphe-core wants to be told about (pool_follow.go)
	needsAuth  string      // why the server wants an authorization, set by the OAuth gate
	flow       *authFlow   // a `eriphe connect` in progress
	// The OAuth client typed in the form of a pending server, in memory
	// until the server is saved.
	clientID, clientSecret string
	wake                   chan struct{}
	cancel                 context.CancelFunc // stops its controller, once running
	// provided: a server Eriphe provides itself, in this process, kept
	// whatever the catalog says (provide).
	provided *providedUpstream
}

// providedUpstream is a server Eriphe provides in this process, reached
// like any catalog server (folder_tools.go): its MCP server, and what
// the policy knows of each call, which its own rights decide.
type providedUpstream struct {
	server func() *mcp.Server
	facts  func(t *mcp.Tool, input map[string]any) catalogFacts
	// offered tells whether it has anything to offer now: lent to the
	// brain only then.
	offered func() bool
}

// providedServers are the servers Eriphe provides itself, in this process
// (provide), and whether each is lent as the catalog's are, by name or
// name.tool: eriphe-folders is; eriphe-catalog is lent to no agent
// (tool_review.go). No catalog server may take their names (reserved).
var providedServers = map[string]bool{foldersServer: true, reviewServer: false}

// providedServer tells a server Eriphe provides that a grant may name.
func providedServer(name string) bool { return providedServers[name] }

// providedCall tells a call (mcp__<server>__<tool>) of a server Eriphe
// provides that a grant may name.
func providedCall(name string) bool {
	server, _, ok := splitToolName(name)
	return ok && providedServer(server)
}

// provide adds a server Eriphe provides, which the catalog never removes.
func (p *pool) provide(name string, srv Server, pu *providedUpstream) {
	if _, ok := providedServers[name]; !ok {
		panic("pool: " + name + " is not one of providedServers")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if old := p.ups[name]; old != nil {
		old.stop()
	}
	u := &upstream{p: p, name: name, srv: srv, status: statusConnecting, wake: make(chan struct{}, 1), provided: pu}
	p.ups[name] = u
	p.start(u)
}

// providedNames are the servers Eriphe provides in the pool that offer
// something now.
func (p *pool) providedNames() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for name, u := range p.ups {
		if u.provided != nil && (u.provided.offered == nil || u.provided.offered()) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func newPool(store *Store, servers map[string]Server) *pool {
	p := &pool{store: store, ups: map[string]*upstream{}, pending: map[string]*pendingServer{}, http: &http.Client{Timeout: 0},
		dialLocal: func(context.Context, string, json.RawMessage) (mcp.Transport, error) { return nil, errLocalUnsupported }}
	p.dial = p.dialServer
	for name, s := range servers {
		if s.inTask() {
			continue // no one connects to it but its task's agent
		}
		p.ups[name] = &upstream{p: p, name: name, srv: s, status: statusConnecting, wake: make(chan struct{}, 1)}
	}
	return p
}

func (p *pool) get(name string) *upstream {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ups[name]
}

// run starts one controller per server.
func (p *pool) run(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ctx = ctx
	for _, u := range p.ups {
		p.start(u)
	}
}

// start runs a server's controller in its own context. p.mu is held.
func (p *pool) start(u *upstream) {
	if p.ctx == nil || p.ctx.Err() != nil {
		return // not running yet (run starts it), or stopped
	}
	ctx, cancel := context.WithCancel(p.ctx)
	u.cancel = cancel
	p.running.Go(func() { u.run(ctx) })
}

// wait returns once every controller has ended, after the context run was
// given is done: none is left to touch what the pool shared.
func (p *pool) wait() {
	p.mu.Lock() // a start under way has counted its controller
	p.mu.Unlock()
	p.running.Wait()
}

// stop ends a server's controller and its session; a connect in progress
// fails. p.mu is held.
func (u *upstream) stop() {
	if u.cancel != nil {
		u.cancel()
	}
	u.mu.Lock()
	s, flow := u.session, u.flow
	u.session, u.flow, u.status, u.err = nil, nil, statusError, "removed from the catalog"
	u.mu.Unlock()
	if s != nil {
		s.Close()
	}
	if flow != nil {
		select {
		case flow.results <- flowResult{err: errors.New("the server was changed or removed")}:
		default:
		}
	}
}

// sync makes the pool follow the catalog: new servers are connected,
// removed ones closed, changed ones started over. A server that runs in the
// task (TaskTool) has no upstream.
func (p *pool) sync(servers map[string]Server) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for name, u := range p.ups {
		s, ok := servers[name]
		if (ok && sameServer(s, u.srv)) || u.provided != nil {
			continue
		}
		u.stop()
		delete(p.ups, name)
		log.Printf("server %s: closed (%s)", name, map[bool]string{true: "changed", false: "removed"}[ok])
	}
	for name, s := range servers {
		if _, ok := p.ups[name]; ok || s.inTask() { // in the task: no one connects to it but its task's agent
			continue
		}
		u := &upstream{p: p, name: name, srv: s, status: statusConnecting, wake: make(chan struct{}, 1)}
		p.ups[name] = u
		p.start(u)
	}
}

func sameServer(a, b Server) bool {
	a.Title, b.Title = "", "" // a name for the user changes no connection
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// dialServer is the default dial.
func (p *pool) dialServer(ctx context.Context, u *upstream) (mcp.Transport, error) {
	if u.srv.local() {
		return p.dialLocal(ctx, u.name, u.srv.Run)
	}
	t := &mcp.StreamableClientTransport{Endpoint: u.srv.URL, HTTPClient: p.http, MaxRetries: 3}
	switch u.srv.authKind() {
	case "bearer":
		tok, err := readSecret(u.srv.Auth.BearerFile)
		if err != nil {
			return nil, err
		}
		t.HTTPClient = &http.Client{Transport: bearerTransport{token: tok, base: http.DefaultTransport}}
	case "connection":
		if p.connToken == nil {
			return nil, errors.New("no connection mints tokens here")
		}
		readOnly := u.srv.level() == accessReadOnly
		id := u.srv.Auth.Connection
		source := func(ctx context.Context) (string, error) { return p.connToken(ctx, id, readOnly) }
		if _, err := source(ctx); err != nil {
			return nil, err
		}
		refused := func() {
			if p.connRefused != nil {
				p.connRefused(id, readOnly)
			}
		}
		t.HTTPClient = &http.Client{Transport: tokenTransport{source: source, refused: refused, base: http.DefaultTransport}}
	case "oauth":
		h, err := p.oauthHandler(u)
		if err != nil {
			return nil, err
		}
		t.OAuthHandler = h
	}
	return t, nil
}

// bearerTransport adds a static bearer token to every request.
type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

// run keeps the server connected: after a failure it waits, doubling from
// 1 s to 5 min, or until woken (a connect). A server that needs an
// authorization only waits to be woken.
func (u *upstream) run(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := u.connect(ctx)
		if err == nil || time.Since(start) > 5*time.Minute {
			backoff = time.Second
		}
		u.mu.Lock()
		status := u.status
		u.mu.Unlock()
		var wait <-chan time.Time
		// Waiting for the user, or for local servers to exist: retrying is no use.
		if status != statusNeedsAuth && !errors.Is(err, errLocalUnsupported) {
			wait = time.After(backoff)
			backoff = min(backoff*2, 5*time.Minute)
		}
		select {
		case <-ctx.Done():
		case <-u.wake:
		case <-wait:
		}
	}
}

// reconnect drops the current session, if any, and wakes the controller.
func (u *upstream) reconnect() {
	u.mu.Lock()
	s := u.session
	u.mu.Unlock()
	if s != nil {
		s.Close()
	}
	select {
	case u.wake <- struct{}{}:
	default:
	}
}

// connect opens a session, caches the tools, and waits for it to end.
func (u *upstream) connect(ctx context.Context) error {
	u.mu.Lock()
	flow := u.flow
	u.needsAuth = ""
	if u.status != statusReady {
		u.status = statusConnecting
	}
	u.mu.Unlock()
	timeout := time.Minute
	if flow != nil {
		timeout = flowTimeout + time.Minute // the user authorizes in a browser meanwhile
	}
	if why := u.held(); why != "" {
		u.mu.Lock()
		u.status, u.err, u.needsAuth = statusNeedsAuth, why, why
		u.mu.Unlock()
		log.Printf("server %s: waits for its account to be connected again", u.name)
		return errors.New(why)
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	sess, err := u.open(cctx)
	if flow != nil {
		u.mu.Lock()
		if u.flow == flow {
			u.flow = nil
		}
		u.mu.Unlock()
		flow.finish(err)
	}
	if err != nil {
		u.mu.Lock()
		u.status, u.err = statusError, err.Error()
		if u.needsAuth != "" {
			u.status, u.err = statusNeedsAuth, u.needsAuth
		}
		u.mu.Unlock()
		log.Printf("server %s: %s", u.name, u.err)
		return err
	}
	log.Printf("server %s: ready", u.name)
	stop := context.AfterFunc(ctx, func() { sess.Close() })
	defer stop()
	sess.Wait()
	u.mu.Lock()
	if u.session == sess {
		u.session = nil
		if u.status == statusReady {
			u.status, u.err = statusConnecting, "disconnected"
		}
	}
	u.mu.Unlock()
	return nil
}

// open connects and lists the tools; the server is ready once it has them.
func (u *upstream) open(ctx context.Context) (*mcp.ClientSession, error) {
	var tr mcp.Transport
	var err error
	if u.provided != nil {
		ct, st := mcp.NewInMemoryTransports()
		if _, err := u.provided.server().Connect(context.WithoutCancel(ctx), st, nil); err != nil {
			return nil, err
		}
		tr = ct
	} else if tr, err = u.p.dial(ctx, u); err != nil {
		return nil, err
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "eriphe-core", Version: version}, &mcp.ClientOptions{
		KeepAlive: 30 * time.Second,
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
			go u.refreshTools()
		},
		ResourceListChangedHandler: func(context.Context, *mcp.ResourceListChangedRequest) {
			go u.refreshResources()
		},
		ResourceUpdatedHandler: func(_ context.Context, r *mcp.ResourceUpdatedNotificationRequest) {
			if r != nil && r.Params != nil {
				u.updated(r.Params.URI)
			}
		},
	})
	sess, err := client.Connect(ctx, tr, nil)
	if err != nil {
		return nil, err
	}
	tools, err := listTools(ctx, sess)
	if err != nil {
		sess.Close()
		return nil, err
	}
	tools, held := u.p.pinned(u, tools) // tool_pins.go
	u.mu.Lock()
	was := listingSig(u.tools, u.unaccepted)
	u.session, u.tools, u.unaccepted, u.resources, u.status, u.err = sess, tools, held, nil, statusReady, ""
	u.mu.Unlock()
	u.listed(was, tools, held)
	go u.refreshResources()
	go u.resubscribe() // a new session knows nothing of the last one's subscriptions
	return sess, nil
}

// refreshResources lists the server's resources again, if it has some.
func (u *upstream) refreshResources() {
	u.mu.Lock()
	sess := u.session
	u.mu.Unlock()
	if sess == nil {
		return
	}
	var uris []string
	if r := sess.InitializeResult(); r != nil && r.Capabilities != nil && r.Capabilities.Resources != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		for res, err := range sess.Resources(ctx, nil) {
			if err != nil {
				log.Printf("server %s: resources: %v", u.name, err)
				return
			}
			uris = append(uris, res.URI)
		}
	}
	u.mu.Lock()
	if u.session == sess {
		u.resources = uris
	}
	u.mu.Unlock()
}

// resourceURIs are the server's resources, as last listed.
func (u *upstream) resourceURIs() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.resources)
}

func listTools(ctx context.Context, sess *mcp.ClientSession) ([]*mcp.Tool, error) {
	var tools []*mcp.Tool
	for t, err := range sess.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		if setupTool(t) {
			continue // eriphe-core's own, never lent (cloud.go)
		}
		tools = append(tools, t)
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	return tools, nil
}

func (u *upstream) refreshTools() {
	u.mu.Lock()
	sess := u.session
	u.mu.Unlock()
	if sess == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	tools, err := listTools(ctx, sess)
	if err != nil {
		log.Printf("server %s: tools: %v", u.name, err)
		return
	}
	tools, held := u.p.pinned(u, tools)
	u.mu.Lock()
	if u.session != sess {
		u.mu.Unlock()
		return
	}
	was := listingSig(u.tools, u.unaccepted)
	u.tools, u.unaccepted = tools, held
	u.mu.Unlock()
	u.listed(was, tools, held)
}

// listed tells toolsListed, once the server's tools are set, when they
// are not what they were.
func (u *upstream) listed(was string, tools, held []*mcp.Tool) {
	if listingSig(tools, held) != was && u.p.toolsListed != nil {
		u.p.toolsListed(u.name)
	}
}

// snapshot is the server's state at one moment.
func (u *upstream) snapshot() (status, errText string, tools []*mcp.Tool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.status, u.err, u.tools
}

// version is what the server said it is when its session opened (its
// serverInfo); "" before, or when it says nothing.
func (u *upstream) version() string {
	u.mu.Lock()
	sess := u.session
	u.mu.Unlock()
	if sess == nil {
		return ""
	}
	if r := sess.InitializeResult(); r != nil && r.ServerInfo != nil {
		return r.ServerInfo.Version
	}
	return ""
}

func (u *upstream) tool(name string) *mcp.Tool {
	_, _, tools := u.snapshot()
	for _, t := range tools {
		if t.Name == name {
			return t
		}
	}
	return nil
}

// held is why the server waits for an account to be connected again, or "".
func (u *upstream) held() string {
	if u.p == nil || u.p.authHold == nil {
		return ""
	}
	why, _ := u.p.authHold(u.name)
	return why
}

// call forwards one tool call, within the server's timeout.
func (u *upstream) call(ctx context.Context, tool string, args json.RawMessage) (*mcp.CallToolResult, error) {
	if slices.Contains(u.heldTools(), tool) {
		return nil, errHeldTool // tool_pins.go
	}
	sess, err := u.live()
	if err != nil {
		return nil, err
	}
	timeout := time.Duration(u.srv.Timeout) * time.Second
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	params := &mcp.CallToolParams{Name: tool}
	if len(args) > 0 {
		params.Arguments = args
	}
	res, err := sess.CallTool(ctx, params)
	if err == nil && res != nil && res.IsError {
		if got, want := u.version(), ownToolVersion(u.srv); want != "" && behind(got, want) {
			// The brain is told the likely cause, not left to guess.
			res.Content = append(res.Content, &mcp.TextContent{Text: fmt.Sprintf("(This tool runs version %s, Eriphe %s: "+
				"it may not read the configuration Eriphe gives it. Its machine restarts it with version %s once it has it; "+
				"the user sees it in Settings → Tools.)", got, want, want)})
		}
	}
	return res, err
}

// live is the server's session, or why it cannot be used.
func (u *upstream) live() (*mcp.ClientSession, error) {
	if why := u.held(); why != "" {
		_, where := u.p.authHold(u.name)
		return nil, fmt.Errorf("server %s cannot be used: %s; the user reconnects it in the workspace (%s)", u.name, why, where)
	}
	u.mu.Lock()
	sess, status, errText := u.session, u.status, u.err
	u.mu.Unlock()
	if sess == nil {
		if status == statusNeedsAuth {
			return nil, fmt.Errorf("server %s needs an authorization: the user must run `eriphe connect %s`", u.name, u.name)
		}
		return nil, fmt.Errorf("server %s is not connected (%s %s)", u.name, status, errText)
	}
	return sess, nil
}

// read reads one of the server's resources.
func (u *upstream) read(ctx context.Context, uri string) (*mcp.ReadResourceResult, error) {
	sess, err := u.live()
	if err != nil {
		return nil, err
	}
	return sess.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
}

// readOnly tells whether a catalog tool, by its Claude Code name, is
// read-only by its own annotations on a server whose reads are free.
func (p *pool) readOnly(claudeName string) bool {
	if p == nil {
		return false
	}
	server, tool, ok := splitToolName(claudeName)
	if !ok {
		return false
	}
	u := p.get(server)
	if u == nil || !u.srv.freeReads() {
		return false
	}
	t := u.toolByClaudeName(tool)
	return t != nil && t.Annotations != nil && t.Annotations.ReadOnlyHint
}

// toolByClaudeName finds a tool by the name Claude Code gives it.
func (u *upstream) toolByClaudeName(name string) *mcp.Tool {
	_, _, tools := u.snapshot()
	for _, t := range tools {
		if t.Name == name || claudeToolName(u.name, t.Name) == claudeToolName(u.name, name) {
			return t
		}
	}
	return nil
}
