package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The per-task proxy. A task's MCP configuration names, for every catalog
// server it was granted, its own device (callback-url/mcp/<server>, with the
// task's secret); the device relays to eriphe-core with its own secret and the
// task's id:
//
//	/v1/device/tasks/{id}/mcp/{server}   (device secret)
//
// eriphe-core serves there an MCP server made of the upstream's cached
// tools that the task's grant covers, and forwards each call upstream with
// the real credential. A call must also have been allowed through the
// permission policy first (a ticket, one per allowed request): an agent that
// found its task's secret cannot call a tool behind its agent's back.

type proxyServerKey struct{}

// taskMCPHandler serves the per-task MCP endpoints, for devices.
func (c *core) taskMCPHandler() http.Handler {
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		s, _ := r.Context().Value(proxyServerKey{}).(*mcp.Server)
		return s
	}, &mcp.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		device, ok := c.deviceFromRequest(r)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		t, err := c.store.task(r.PathValue("id"))
		if err != nil || t.Device != device || finished(t.State) {
			http.Error(w, "no such task on this device", http.StatusNotFound)
			return
		}
		server := r.PathValue("server")
		r.Header.Del(brainCallHeader) // only eriphe-core says it (brain_budget.go)
		if server == selfServer {
			// eriphe-core's own tools, for an assistant that launches tasks,
			// without self_url: what the bearer token gives at /mcp.
			a, _, ok := c.assistantOf(t)
			var s *mcp.Server
			switch {
			case !ok:
			case a.can(powerLaunchesTasks):
				if a.SelfURL == "" {
					s = c.self
				}
			}
			if s == nil {
				http.Error(w, "this task has no access to "+server, http.StatusForbidden)
				return
			}
			if a.Role == assistantRoleBrain {
				r.Header.Set(brainCallHeader, "1") // the brain's calls: held to its budget (brain_budget.go)
			}
			h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), proxyServerKey{}, s)))
			return
		}
		if server == nodesServer && t.Kind == "worker" && c.nodes != nil && c.taskNode(t.ID) != "" {
			h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), proxyServerKey{}, c.taskNodesServer(t)))) // task_nodes.go
			return
		}
		grant := c.taskGrant(t)
		if !slices.Contains(grantServers(grant), server) || c.pool.get(server) == nil {
			http.Error(w, "this task has no access to "+server, http.StatusForbidden)
			return
		}
		s := c.taskServer(t.ID, grant, server)
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), proxyServerKey{}, s)))
	})
}

// taskGrant is what a task may use of the catalog: an assistant's comes
// from its spec and the catalog (assistantGrant), a worker's from run_task.
func (c *core) taskGrant(t *TaskRow) []string {
	if a, _, ok := c.assistantOf(t); ok {
		return c.assistantGrant(a)
	}
	if isRoleKind(t.Kind) {
		return nil // an assistant's task none owns any more
	}
	return splitGrant(t.Tools)
}

// brainGrant is what the brain may use of the catalog (assistantGrant).
func (c *core) brainGrant() []string {
	b := c.conf().brain()
	if b == nil {
		return nil
	}
	return c.assistantGrant(*b)
}

type catalogTool struct{ server, tool string }

// lentTools are the tools of the catalog that are not Never, as the pool
// lists them now: the brain sees them all, and the grid decides each call.
func (c *core) lentTools() []catalogTool {
	var out []catalogTool
	for _, name := range c.catalogNames() {
		u := c.pool.get(name)
		if u == nil {
			continue
		}
		_, _, tools := u.snapshot()
		for _, t := range tools {
			if lends(u.srv, t) {
				out = append(out, catalogTool{name, t.Name})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].server+"."+out[i].tool < out[j].server+"."+out[j].tool
	})
	return out
}

// globEscape makes a tool name match only itself in a grant.
func globEscape(s string) string { return globChars.ReplaceAllString(s, `\$0`) }

var globChars = regexp.MustCompile(`[\\*?\[]`)

// freeCall tells whether a call is a Read at Free in the user's grid: on a
// server of several accounts, at the value of the account it names.
func (c *core) freeCall(claudeName string, input map[string]any) bool {
	f := c.pool.facts(claudeName, input)
	return f.read && f.free() && !f.noAccount
}

// freeAhead tells whether a free call may skip the policy, allowed in
// advance to the brain or made by eriphe-core itself with no one's yes (a
// block's source; a monitor is approved: monitorWhy): not a read of the
// open web, which must see the turn's taint as WebFetch does. A write
// always goes through the policy.
func (c *core) freeAhead(claudeName string, input map[string]any) bool {
	f := c.pool.facts(claudeName, input)
	return f.read && f.free() && !f.noAccount && !f.openWorld
}

// readsFreely tells whether a task is an assistant's whose role reads freely.
func (c *core) readsFreely(taskID string) bool {
	n := c.assistantOwning(taskID)
	if n == "" {
		return false
	}
	a, ok := c.conf().Assistants[n]
	return ok && assistantRoles[a.Role].FreeReads
}

// brainFreeReads are the Claude Code names of the free reads: the device of
// an assistant that reads freely allows them in advance, so they never
// wait for a permission.
func (c *core) brainFreeReads() []string {
	var out []string
	for _, r := range c.lentTools() {
		if name := claudeToolName(r.server, r.tool); c.freeAhead(name, nil) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// freeReadsIn are the free reads a grant covers, as its agent names them:
// allowed in advance to an assistant that is lent them.
func (c *core) freeReadsIn(grant []string) []string {
	var out []string
	for _, r := range c.lentTools() {
		if name := claudeToolName(r.server, r.tool); grantAllows(grant, r.server, r.tool) && c.freeAhead(name, nil) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// actingGrant is what a grant lends beyond believed reads: an entry
// covering a tool that is not read-only by a believed annotation, or no
// tool at all (nothing vouches for it).
func (c *core) actingGrant(grant []string) []string {
	var out []string
	for _, g := range grant {
		g = strings.TrimSpace(g)
		server, _, _ := strings.Cut(g, ".")
		var tools []*mcp.Tool
		var srv Server
		if u := c.pool.get(server); u != nil {
			_, _, tools = u.snapshot()
			srv = u.srv
		}
		covered, acts := 0, false
		for _, t := range tools {
			if grantAllows([]string{g}, server, t.Name) && lends(srv, t) {
				covered++
				acts = acts || !c.pool.readOnly(claudeToolName(server, t.Name))
			}
		}
		if acts || covered == 0 {
			out = append(out, g)
		}
	}
	return out
}

// specServers are the catalog servers a task's device must relay for it:
// not those that run in the task (taskTools).
func (c *core) specServers(t *TaskRow) []string {
	var out []string
	for _, s := range grantServers(c.taskGrant(t)) {
		if srv, ok := c.conf().Servers[s]; (ok && !srv.inTask()) || providedServer(s) {
			out = append(out, s)
		}
	}
	return out
}

// taskTools are the servers that run in a worker's task (TaskTool) its
// grant lends, but those at Never: each as its agent starts it in its
// container, an MCP server over stdio in .mcp.json's form (the device's
// parseMCPServer). A grant entry server.tool lends the whole server: what
// runs in the task is the container's, not one tool's.
func (c *core) taskTools(t *TaskRow) map[string]any {
	out := map[string]any{}
	for _, name := range grantServers(c.taskGrant(t)) {
		srv, ok := c.conf().Servers[name]
		if !ok || !srv.taskLent() {
			continue
		}
		def := map[string]any{"type": "stdio", "command": srv.Task.Command}
		if len(srv.Task.Args) > 0 {
			def["args"] = slices.Clone(srv.Task.Args)
		}
		if len(srv.Task.Env) > 0 {
			def["env"] = maps.Clone(srv.Task.Env)
		}
		out[name] = def
	}
	return out
}

// taskServer is the MCP server one task sees of one catalog server: the
// cached tools its grant covers, with their own input schemas.
func (c *core) taskServer(taskID string, grant []string, server string) *mcp.Server {
	u := c.pool.get(server)
	s := mcp.NewServer(&mcp.Implementation{Name: server, Version: version}, nil)
	if u == nil {
		return s
	}
	_, _, tools := u.snapshot()
	for _, tl := range tools {
		if !grantAllows(grant, server, tl.Name) || !lends(u.srv, tl) || !objectSchema(tl.InputSchema) {
			continue
		}
		cp := *tl
		cp.InputSchema = withFileArgsNote(tl.InputSchema, c.fileArgs(u, tl))
		name := tl.Name
		s.AddTool(&cp, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return c.proxyCall(ctx, taskID, grant, u, name, req.Params.Arguments), nil
		})
	}
	return s
}

// objectSchema tells whether an input schema is an object, as the SDK
// requires of a tool: a server's odd tool is left out rather than crash.
func objectSchema(schema any) bool {
	raw, err := json.Marshal(schema)
	if err != nil {
		return false
	}
	var m map[string]any
	return json.Unmarshal(raw, &m) == nil && m["type"] == "object"
}

// onlyReads tells a call of tool t (nil when unknown) that only reads: its
// own annotations mark it read-only, or its access policy counts it in
// Read (the user may file an unmarked tool there).
func onlyReads(t *mcp.Tool, f catalogFacts) bool {
	return f.read || t != nil && t.Annotations != nil && t.Annotations.ReadOnlyHint
}

// proxyCall forwards one call of a task upstream, once it is granted and
// allowed. Failures come back as tool errors, which the agent reads.
func (c *core) proxyCall(ctx context.Context, taskID string, grant []string, u *upstream, tool string, args json.RawMessage) *mcp.CallToolResult {
	if !grantAllows(grant, u.name, tool) {
		return toolError("this tool was not lent to the task")
	}
	var input map[string]any
	if len(args) > 0 && json.Unmarshal(args, &input) != nil {
		return toolError("arguments must be a JSON object")
	}
	claude := claudeToolName(u.name, tool)
	f := c.pool.facts(claude, input)
	acting := false // allowed by a ticket, not read freely
	switch {
	case f.noAccount:
		return toolError("the accounts of this tool do not have the same access in Eriphe: give account, the account this call is for")
	case f.value == gridNever:
		return toolError("this tool is not allowed in Eriphe, for this account or at all")
	case c.store.useTicket(taskID, claude, input):
		acting = true
	case c.readsFreely(taskID) && c.freeAhead(claude, input):
		// The brain reads freely: no permission round trip, a decision on record all the same.
		c.store.logDecision(taskID, "", claude, input, decideAllow, byPolicy, "lecture libre du cerveau")
	default:
		return toolError("this call was not allowed through Eriphe's permissions: ask for it as usual")
	}
	// A node's file goes as its bytes, once the call is allowed with its
	// reference (tool_files.go).
	args, external, err := c.withNodeFiles(c.fileArgs(u, u.tool(tool)), args)
	if err != nil {
		return toolError(err.Error())
	}
	c.filesRead(taskID, external) // an external node's file: as reading it, before the call
	brain := taskID == c.brainTaskID()
	var took spent
	if brain && !onlyReads(u.tool(tool), f) {
		var why string
		if why, took = c.turn.chargeCatalog(); why != "" {
			return toolError(why) // the brain's budget (brain_budget.go)
		}
	}
	c.calledCatalog(taskID, u.name, tool) // what a task reads taints it, and the brain's turn (turn_taint.go)
	start := time.Now()
	res, err := u.call(ctx, tool, args)
	log.Printf("task %s: %s.%s %dms err=%v", taskID, u.name, tool, time.Since(start).Milliseconds(), err != nil)
	if err != nil || res.IsError {
		c.turn.refund(took) // it changed nothing
	}
	if err != nil {
		return toolError(err.Error())
	}
	if res.IsError {
		return res
	}
	if acting && brain {
		c.traceBrainCall(u.name, tool)
	}
	return res
}

// traceBrainCall writes a call the brain made with the user's permission
// in the trace of the node it talks to (the page the user spoke from),
// else, from the home, of the node its turn is about (the last it named):
// what it did there stays on record, though no version is written. A turn
// of the home that named no node logs it nowhere but the decisions.
func (c *core) traceBrainCall(server, tool string) {
	if c.nodes == nil {
		return
	}
	id := c.turn.talkNode()
	if id == "" {
		id = c.turn.aboutNode()
	}
	if id == "" {
		return
	}
	if err := c.nodes.AppendTrace(id, "eriphe", "Appel : "+server+"/"+tool+"."); err != nil {
		log.Printf("brain call %s/%s: trace of %s: %v", server, tool, id, err)
	}
}

func toolError(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}
}

// Tickets: an allowed permission request for a catalog tool lets one call
// with that exact input through, within 30 minutes.
const ticketSchema = `CREATE TABLE IF NOT EXISTS tickets (
  task_id TEXT NOT NULL, tool TEXT NOT NULL, input_hash TEXT NOT NULL, time INTEGER NOT NULL);`

func init() { extraSchema = append(extraSchema, ticketSchema) }

const ticketTTL = 30 * time.Minute

// inputHash identifies an input by its canonical JSON (sorted keys).
func inputHash(input map[string]any) string {
	if input == nil {
		input = map[string]any{}
	}
	raw, _ := json.Marshal(input)
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

// normalizeToolName is a tool name as Claude Code would write it.
func normalizeToolName(tool string) string {
	if server, name, ok := splitToolName(tool); ok {
		return claudeToolName(server, name)
	}
	return tool
}

func (s *Store) addTicket(taskID, tool string, input map[string]any) {
	s.db.Exec(`DELETE FROM tickets WHERE time < ?`, time.Now().Add(-ticketTTL).Unix())
	s.db.Exec(`INSERT INTO tickets (task_id, tool, input_hash, time) VALUES (?, ?, ?, ?)`,
		taskID, normalizeToolName(tool), inputHash(input), time.Now().Unix())
}

// useTicket consumes the ticket of a call: false if there is none.
func (s *Store) useTicket(taskID, tool string, input map[string]any) bool {
	res, err := s.db.Exec(`DELETE FROM tickets WHERE rowid = (SELECT rowid FROM tickets
		WHERE task_id = ? AND tool = ? AND input_hash = ? AND time >= ? ORDER BY time LIMIT 1)`,
		taskID, normalizeToolName(tool), inputHash(input), time.Now().Add(-ticketTTL).Unix())
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

// serverInfo is what the CLI and the brain see of a catalog server.
type serverInfo struct {
	Name   string `json:"name"`
	Named  string `json:"title,omitempty"` // the user's title for it, if any
	Use    string `json:"use"`
	Kind   string `json:"kind"`   // remote, local or task (it runs in the task)
	Source string `json:"source"` // config (the file) or workspace
	URL    string `json:"url,omitempty"`
	Auth   string `json:"auth"`   // bearer, oauth, none or local
	Access string `json:"access"` // what Eriphe may do on it (access.go)
	// TrustedContent: the user marked it trusted (tool_trust.go): what it
	// returns is theirs, and reading it taints nothing.
	TrustedContent bool       `json:"trusted_content,omitempty"`
	Status         string     `json:"status"`
	Error          string     `json:"error,omitempty"`
	Connect        string     `json:"connect,omitempty"` // what the user runs when it needs an authorization
	RedirectURI    string     `json:"redirect_uri,omitempty"`
	ToolCount      int        `json:"tool_count"`
	Tools          []toolInfo `json:"tools,omitempty"`
	// Version is what the server says it is; Want, for one of Eriphe's own
	// tools that is not eriphe-core's version, the one it must be.
	Version string `json:"version,omitempty"`
	Want    string `json:"want_version,omitempty"`
}

type toolInfo struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	ReadOnly    bool   `json:"read_only,omitempty"` // by the server's own annotation
	Category    string `json:"category,omitempty"`  // read, change, delete or send
	Value       string `json:"value,omitempty"`     // free, approval or never; the strictest of its accounts
	// Accounts is its value in each account, on a server of several.
	Accounts map[string]string `json:"accounts,omitempty"`
}

// listServers describes the catalog, or one server of it; withTools adds
// each tool with a short description.
func (c *core) listServers(only string, withTools bool) []serverInfo {
	out := []serverInfo{}
	trusted := c.trustedServers()
	for name, s := range c.conf().Servers {
		if only != "" && name != only {
			continue
		}
		info := serverInfo{Name: name, Named: s.Title, Use: s.Use, Kind: "remote", URL: s.URL, Auth: s.authKind(),
			Access: s.level(), TrustedContent: trusted[name], Status: statusConnecting, Source: sourceWorkspace}
		if _, ok := c.base.Servers[name]; ok {
			info.Source = sourceConfig
		}
		if s.local() {
			info.Kind = "local"
		}
		if s.inTask() {
			// Nothing to connect: it starts in each task it is lent to,
			// Free or Never as a whole (TaskTool).
			info.Kind, info.Status, info.Access = "task", statusReady, gridFree
			if !s.taskLent() {
				info.Access = gridNever
			}
		}
		if o := oauthOf(s); o != nil {
			info.RedirectURI = o.RedirectURI
			// The CLI's hint: a loopback redirect only (not the workspace's callback).
			if reg := c.store.oauthClient(name); info.RedirectURI == "" && reg != nil && loopbackRedirect(reg.RedirectURI) {
				info.RedirectURI = reg.RedirectURI
			}
			if info.RedirectURI == "" && c.signedInWithBuiltinClient(name) {
				info.RedirectURI = builtinRedirect
			}
		}
		if u := c.pool.get(name); u != nil {
			status, errText, tools := u.snapshot()
			// Read only: its reads alone are shown, as they alone are lent.
			tools = slices.DeleteFunc(slices.Clone(tools), func(t *mcp.Tool) bool { return !lends(s, t) })
			info.Status, info.Error, info.ToolCount = status, truncate(errText, 300), len(tools)
			info.Version = u.version()
			if want := ownToolVersion(s); want != "" && behind(info.Version, want) {
				info.Want = want
			}
			if withTools {
				for _, t := range tools {
					ti := toolInfo{Name: t.Name, Description: truncate(oneLine(t.Description), 160)}
					ti.ReadOnly = t.Annotations != nil && t.Annotations.ReadOnlyHint
					f := s.toolFacts(t, nil)
					ti.Category, ti.Value = f.category, f.value
					for account, a := range s.accountAccesses() {
						if ti.Accounts == nil {
							ti.Accounts = map[string]string{}
						}
						_, ti.Accounts[account] = a.of(t)
					}
					info.Tools = append(info.Tools, ti)
				}
			}
		}
		if info.Status == statusNeedsAuth {
			info.Connect = "eriphe connect " + name
			if c.pool.authHold != nil {
				if why, where := c.pool.authHold(name); why != "" {
					info.Connect = where // in the workspace, not a command
				}
			}
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func oauthOf(s Server) *OAuthConfig {
	if s.Auth == nil {
		return nil
	}
	return s.Auth.OAuth
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
