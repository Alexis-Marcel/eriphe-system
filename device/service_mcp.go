package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Each service is a streamable HTTP MCP endpoint through the tunnel,
// /v1/services/{name}/mcp, which only eriphe-core can reach.
//
//   - http: a reverse proxy to the container.
//   - stdio: a bridge. The device is the only client of the container's
//     process, over its stdin and stdout, and serves its tools again as an
//     MCP server of its own, so several sessions of eriphe-core share one
//     process. The process sees one client: whatever state it keeps
//     (a selected mailbox, a working directory, a login) is shared by every
//     session, and its notifications (progress, logs) and its requests
//     (sampling, elicitation) are not relayed. Its tools and its resources
//     (the mail server's mail://events) are relayed, and so are the
//     subscriptions to its resources when it offers them: the bridge
//     follows a resource upstream while at least one session follows it,
//     and tells those sessions each time the process says it changed
//     (subscribe, relayUpdated). The bridge outlives the container:
//     sessions survive a restart, the tools and resources are listed again
//     (list_changed) and the resources followed subscribed to again when it
//     comes back.

// serviceRequestMax is the largest request the bridge takes: a call may
// carry one of a node's files (5 MiB, sent as base64 by eriphe-core), past
// the SDK's 4 MiB default; the stdio line it becomes stays under the SDK's
// 16 MiB.
const serviceRequestMax = 12 << 20

func (n *device) handleServiceMCP(w http.ResponseWriter, r *http.Request) {
	s := n.getService(r.PathValue("name"))
	if s == nil {
		http.Error(w, "no such service on this device", http.StatusNotFound)
		return
	}
	if s.bridge != nil {
		s.bridge.ServeHTTP(w, r)
		return
	}
	s.mu.Lock()
	target := s.target
	s.mu.Unlock()
	if target == "" {
		http.Error(w, "the service is not running", http.StatusServiceUnavailable)
		return
	}
	u, err := url.Parse(target)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.URL.Path, pr.Out.URL.RawPath = u.Scheme, u.Host, u.Path, ""
			// A localhost Host, which servers with DNS rebinding protection accept.
			pr.Out.Host = "localhost:" + u.Port()
		},
		FlushInterval: -1, // server-sent events go through as they come
	}
	proxy.ServeHTTP(w, r)
}

// bridge serves the tools and resources of a stdio MCP server to many
// sessions.
type bridge struct {
	name string

	mu      sync.Mutex
	server  *mcp.Server  // created at the first connection, with the server's name and instructions
	handler http.Handler // its streamable HTTP endpoint
	cs      *mcp.ClientSession
	tools   map[string]bool
	res     map[string]bool // resources, by URI
	// subs are the sessions following each resource, by URI: the bridge
	// follows a resource upstream while it has one.
	subs map[string]map[*mcp.ServerSession]bool
}

func newBridge(name string) *bridge {
	return &bridge{name: name, tools: map[string]bool{}, res: map[string]bool{}, subs: map[string]map[*mcp.ServerSession]bool{}}
}

func (b *bridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	h := b.handler
	b.mu.Unlock()
	if h == nil {
		http.Error(w, "the service is starting", http.StatusServiceUnavailable)
		return
	}
	h.ServeHTTP(w, r)
}

var errRestarting = errors.New("the service is restarting, try again shortly")

// serve speaks MCP with the server on r and w: it initializes, publishes
// its tools and resources, calls ready, and returns when the connection
// ends.
func (b *bridge) serve(ctx context.Context, r io.ReadCloser, w io.WriteCloser, ready func()) error {
	client := mcp.NewClient(&mcp.Implementation{Name: "eriphe-device", Version: "0"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(_ context.Context, req *mcp.ToolListChangedRequest) {
			go func() {
				if err := b.syncTools(context.Background(), req.Session); err != nil {
					log.Printf("service %s: tools: %v", b.name, err)
				}
			}()
		},
		ResourceListChangedHandler: func(_ context.Context, req *mcp.ResourceListChangedRequest) {
			go func() {
				if err := b.syncResources(context.Background(), req.Session); err != nil {
					log.Printf("service %s: resources: %v", b.name, err)
				}
			}()
		},
		ResourceUpdatedHandler: func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) {
			if req.Params != nil {
				go b.relayUpdated(req.Params.URI)
			}
		},
	})
	cctx, cancel := context.WithTimeout(ctx, serviceStartup)
	cs, err := client.Connect(cctx, &mcp.IOTransport{Reader: r, Writer: w}, nil)
	cancel()
	if err != nil {
		r.Close()
		w.Close()
		return fmt.Errorf("initialize: %w", err)
	}
	b.mu.Lock()
	if b.server == nil {
		init := cs.InitializeResult()
		impl := &mcp.Implementation{Name: b.name, Version: "0"}
		opts := &mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{ListChanged: true}}}
		if init != nil && init.ServerInfo != nil {
			impl = init.ServerInfo
			opts.Instructions = init.Instructions
		}
		if offersResources(cs) {
			opts.Capabilities.Resources = &mcp.ResourceCapabilities{ListChanged: true}
			if offersSubscribe(cs) {
				opts.Capabilities.Resources.Subscribe = true
				opts.SubscribeHandler, opts.UnsubscribeHandler = b.subscribe, b.unsubscribe
			}
		}
		b.server = mcp.NewServer(impl, opts)
		b.handler = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return b.server },
			&mcp.StreamableHTTPOptions{DisableLocalhostProtection: true, SessionTimeout: time.Hour, MaxRequestBodyBytes: serviceRequestMax})
	}
	b.cs = cs
	b.mu.Unlock()
	if err := b.syncTools(ctx, cs); err != nil {
		cs.Close()
		b.detach(cs)
		return fmt.Errorf("tools/list: %w", err)
	}
	if err := b.syncResources(ctx, cs); err != nil {
		cs.Close()
		b.detach(cs)
		return fmt.Errorf("resources/list: %w", err)
	}
	b.resubscribe(cs)
	ready()
	err = cs.Wait()
	b.detach(cs)
	return err
}

func (b *bridge) detach(cs *mcp.ClientSession) {
	b.mu.Lock()
	if b.cs == cs {
		b.cs = nil
	}
	b.mu.Unlock()
}

func (b *bridge) current() *mcp.ClientSession {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cs
}

// syncTools makes the bridge's tools those of the server.
func (b *bridge) syncTools(ctx context.Context, cs *mcp.ClientSession) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var tools []*mcp.Tool
	for t, err := range cs.Tools(ctx, nil) {
		if err != nil {
			return err
		}
		tools = append(tools, t)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cs != cs {
		return nil // an older connection
	}
	seen := map[string]bool{}
	for _, t := range tools {
		if err := addTool(b.server, t, b.call); err != nil {
			log.Printf("service %s: tool %s skipped: %v", b.name, t.Name, err)
			continue
		}
		seen[t.Name] = true
	}
	var gone []string
	for name := range b.tools {
		if !seen[name] {
			gone = append(gone, name)
		}
	}
	if len(gone) > 0 {
		b.server.RemoveTools(gone...)
	}
	b.tools = seen
	return nil
}

func offersResources(cs *mcp.ClientSession) bool {
	init := cs.InitializeResult()
	return init != nil && init.Capabilities != nil && init.Capabilities.Resources != nil
}

// syncResources makes the bridge's resources those of the server (none
// when it offers none).
func (b *bridge) syncResources(ctx context.Context, cs *mcp.ClientSession) error {
	var res []*mcp.Resource
	if offersResources(cs) {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		for r, err := range cs.Resources(ctx, nil) {
			if err != nil {
				return err
			}
			res = append(res, r)
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cs != cs {
		return nil // an older connection
	}
	seen := map[string]bool{}
	for _, r := range res {
		b.server.AddResource(r, b.read)
		seen[r.URI] = true
	}
	var gone []string
	for uri := range b.res {
		if !seen[uri] {
			gone = append(gone, uri)
		}
	}
	if len(gone) > 0 {
		b.server.RemoveResources(gone...)
	}
	b.res = seen
	return nil
}

func offersSubscribe(cs *mcp.ClientSession) bool {
	init := cs.InitializeResult()
	return offersResources(cs) && init.Capabilities.Resources.Subscribe
}

// subscribe is a session following a resource: the first one makes the
// bridge follow it upstream. The process refusing it refuses the session.
func (b *bridge) subscribe(ctx context.Context, req *mcp.SubscribeRequest) error {
	uri := req.Params.URI
	b.mu.Lock()
	b.prune()
	first := len(b.subs[uri]) == 0
	if b.subs[uri] == nil {
		b.subs[uri] = map[*mcp.ServerSession]bool{}
	}
	b.subs[uri][req.Session] = true
	cs := b.cs
	b.mu.Unlock()
	if !first || cs == nil {
		return nil // followed already, or once the process is back (resubscribe)
	}
	if err := upstreamSubscribe(ctx, cs, uri); err != nil {
		b.mu.Lock()
		delete(b.subs[uri], req.Session)
		if len(b.subs[uri]) == 0 {
			delete(b.subs, uri)
		}
		b.mu.Unlock()
		return err
	}
	return nil
}

// unsubscribe is a session no longer following a resource: the last one
// makes the bridge stop following it upstream.
func (b *bridge) unsubscribe(_ context.Context, req *mcp.UnsubscribeRequest) error {
	b.mu.Lock()
	if s := b.subs[req.Params.URI]; s != nil {
		delete(s, req.Session)
	}
	gone, cs := b.prune(), b.cs
	b.mu.Unlock()
	upstreamUnsubscribe(cs, gone)
	return nil
}

// prune forgets the sessions that ended without unsubscribing, and gives
// the resources no session follows any more. b.mu is held.
func (b *bridge) prune() []string {
	live := map[*mcp.ServerSession]bool{}
	if b.server != nil {
		for ss := range b.server.Sessions() {
			live[ss] = true
		}
	}
	var gone []string
	for uri, s := range b.subs {
		for ss := range s {
			if !live[ss] {
				delete(s, ss)
			}
		}
		if len(s) == 0 {
			delete(b.subs, uri)
			gone = append(gone, uri)
		}
	}
	return gone
}

// resubscribe follows upstream, on a new connection, the resources the
// sessions follow: the process knows nothing of the last one's.
func (b *bridge) resubscribe(cs *mcp.ClientSession) {
	b.mu.Lock()
	var uris []string
	for uri := range b.subs {
		uris = append(uris, uri)
	}
	b.mu.Unlock()
	for _, uri := range uris {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		if err := upstreamSubscribe(ctx, cs, uri); err != nil {
			log.Printf("service %s: subscribe %s: %v", b.name, uri, err)
		}
		cancel()
	}
}

// relayUpdated tells the sessions following uri that the process said it
// changed (the server tells only those that subscribed).
func (b *bridge) relayUpdated(uri string) {
	b.mu.Lock()
	srv := b.server
	gone, cs := b.prune(), b.cs
	b.mu.Unlock()
	upstreamUnsubscribe(cs, gone)
	if srv != nil {
		srv.ResourceUpdated(context.Background(), &mcp.ResourceUpdatedNotificationParams{URI: uri})
	}
}

// upstreamSubscribe asks the process for uri's updates. On the 2026-07-28
// protocol the SDK opens a subscriptions/listen stream in the background
// and returns at once; on older ones it is a resources/subscribe request.
func upstreamSubscribe(ctx context.Context, cs *mcp.ClientSession, uri string) error {
	return cs.Subscribe(ctx, &mcp.SubscribeParams{URI: uri})
}

func upstreamUnsubscribe(cs *mcp.ClientSession, uris []string) {
	if cs == nil || len(uris) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, uri := range uris {
		cs.Unsubscribe(ctx, &mcp.UnsubscribeParams{URI: uri})
	}
}

// read relays a resource read to the server.
func (b *bridge) read(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	cs := b.current()
	if cs == nil {
		return nil, errRestarting
	}
	return cs.ReadResource(ctx, &mcp.ReadResourceParams{Meta: req.Params.Meta, URI: req.Params.URI})
}

// addTool adds a tool the go-sdk may refuse (a schema that is not an object).
func addTool(s *mcp.Server, t *mcp.Tool, h mcp.ToolHandler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	s.AddTool(t, h)
	return nil
}

// call relays a tool call to the server.
func (b *bridge) call(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	cs := b.current()
	if cs == nil {
		return nil, errRestarting
	}
	p := &mcp.CallToolParams{Meta: req.Params.Meta, Name: req.Params.Name}
	if len(req.Params.Arguments) > 0 && string(req.Params.Arguments) != "null" {
		p.Arguments = json.RawMessage(req.Params.Arguments)
	}
	return cs.CallTool(ctx, p)
}
