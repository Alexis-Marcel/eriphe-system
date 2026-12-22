package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// The tool catalog: MCP servers eriphe-core reaches on behalf of tasks. A
// task never sees a vendor credential: its MCP configuration points at its
// device, which relays to eriphe-core, which calls the server with the real
// credential (see pool.go and proxy.go). Like agents, servers are what the
// brain chooses from: "use" tells it what each one is for.

// Server is one entry of the catalog: remote (url and auth), local (run: a
// container a device runs as a service, see services), or in the task
// (task: a command the agent of each task it is lent to starts in its own
// container, see TaskTool).
type Server struct {
	URL  string      `json:"url,omitempty"`
	Auth *ServerAuth `json:"auth,omitempty"`
	// Run is the container spec of a local server, run by a device. It is
	// read by the services module; the catalog only reaches it through
	// pool.dialLocal.
	Run json.RawMessage `json:"run,omitempty"`
	// Task is a server that runs in the task (TaskTool).
	Task *TaskTool `json:"task,omitempty"`
	Use  string    `json:"use"` // what it is for, for the brain
	// Title is the user's own name for it, shown in the workspace; its
	// name (the key) stays its technical name, in its tools' names.
	Title string `json:"title,omitempty"`
	// Access is what Eriphe may do on it (access.go): read-only, reads (free
	// reads, the rest on approval), ask (everything on approval) or free.
	// Without it, ask.
	Access string `json:"access,omitempty"`
	// AccountAccess is the access level of each account of a server that
	// holds several (the mail, the calendar), by the account's name, as
	// the server's tools take it in their "account" argument. A call is
	// decided at the level of the account it names; access is then what
	// they come to together (access.go).
	AccountAccess map[string]string `json:"account_access,omitempty"`
	// Grid is the value of each category of tools (access_grid.go), in the
	// place of access; a tool's category is what its annotations say
	// (toolCategory).
	Grid *accessGrid `json:"grid,omitempty"`
	// Exceptions give one tool, by its name, its own value; a name with a
	// * is a pattern, for the tools it matches that have none of their own.
	Exceptions map[string]string `json:"exceptions,omitempty"`
	// AccountGrids is a grid per account, in the place of account_access.
	AccountGrids map[string]accountGrid `json:"account_grids,omitempty"`
	// PlaceGrids are the exceptions of a server's places (places.go), by
	// the place's id: a case left empty follows the place's account, a case
	// set goes above or below it (placeAccess).
	PlaceGrids map[string]accessGrid `json:"place_grids,omitempty"`
	// PlaceArgs name a place in a call of a server without places of its
	// own to keep, joined by "/": a repository of the GitHub tool, its
	// owner and repo. Its place_grids are then by that name, lowercased,
	// and its own grid the default of every place.
	PlaceArgs []string `json:"place_args,omitempty"`
	// Timeout of one tool call, in seconds (default 600).
	Timeout int `json:"timeout,omitempty"`
	// AlwaysLoad has a harness that defers MCP tools until they are searched
	// for (Claude Code) load this server's upfront: a search costs a model
	// round trip, too slow for the house at the voice.
	AlwaysLoad bool `json:"always_load,omitempty"`
}

// ServerAuth is how eriphe-core authenticates to a remote server: exactly
// one of a bearer token in a file, OAuth, a connection whose provider
// mints its short tokens (its id; connections.go), or none.
type ServerAuth struct {
	BearerFile string       `json:"bearer_file,omitempty"`
	OAuth      *OAuthConfig `json:"oauth,omitempty"`
	Connection string       `json:"connection,omitempty"`
	None       bool         `json:"none,omitempty"`
}

// OAuthConfig configures the authorization code flow of the MCP
// authorization spec. Without a client, eriphe-core uses a Client ID
// Metadata Document if given and supported, else registers itself (DCR),
// else, when the server takes neither, signs in with Eriphe's published
// client (cimd.go).
type OAuthConfig struct {
	Scopes           []string `json:"scopes,omitempty"`              // empty: what the server advertises
	ClientIDFile     string   `json:"client_id_file,omitempty"`      // a pre-registered client
	ClientSecretFile string   `json:"client_secret_file,omitempty"`  // its secret, if confidential
	ClientMetadata   string   `json:"client_metadata_url,omitempty"` // CIMD: an https URL hosting the client's metadata
	// RedirectURI is the loopback redirect registered for a pre-registered
	// client, e.g. http://127.0.0.1:8976/callback; `eriphe connect` listens on it.
	RedirectURI string `json:"redirect_uri,omitempty"`
}

// TaskTool is a catalog server that runs in the task: an MCP server over
// stdio that the agent of a task it is lent to starts in its own container,
// gone with the task (the browser, worker/base/eriphe-browser). It reaches
// what the task runs on localhost, and nothing of another task's. eriphe-core
// never connects to it, so it knows none of its tools: its value is the
// whole tool's, Free (lent when asked) or Never (Off: lent to none), decided
// at launch, and its calls are the container's own (policy.go, inContainer).
type TaskTool struct {
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Off     bool              `json:"off,omitempty"` // Never: no task gets it
}

func (s Server) local() bool { return len(s.Run) > 0 }

// inTask tells a server that runs in the task (TaskTool).
func (s Server) inTask() bool { return s.Task != nil }

// taskLent tells an in-task server a task may be lent: not at Never.
func (s Server) taskLent() bool { return s.Task != nil && !s.Task.Off }

func (s Server) authKind() string {
	switch {
	case s.local():
		return "local"
	case s.inTask():
		return "task"
	case s.Auth == nil:
		return ""
	case s.Auth.OAuth != nil:
		return "oauth"
	case s.Auth.BearerFile != "":
		return "bearer"
	case s.Auth.Connection != "":
		return "connection"
	default:
		return "none"
	}
}

// serverName is a name Claude Code keeps as is in mcp__<server>__<tool>:
// no underscore, so the tool name splits back unambiguously.
var serverName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)

// reserved are the names of the MCP servers a task already has, and of
// those Eriphe provides (providedServers).
var reserved = append([]string{"eriphe-core", "eriphe-device", nodesServer, queueServer, scenesServer}, slices.Sorted(maps.Keys(providedServers))...)

func (c *Config) checkServers() error {
	for name, s := range c.Servers {
		if !serverName.MatchString(name) || slices.Contains(reserved, name) {
			return fmt.Errorf("server %q: a name of lowercase letters, digits and dashes (not %s)", name, strings.Join(reserved, ", "))
		}
		if isChannelService(name) {
			return fmt.Errorf("server %q: %s… names a channel's service, not a tool", name, channelServicePrefix)
		}
		if s.Use == "" {
			return fmt.Errorf("server %s: use is required (what it is for, for the brain)", name)
		}
		if s.Timeout < 0 {
			return fmt.Errorf("server %s: bad timeout", name)
		}
		if err := s.checkAccess(); err != nil {
			return fmt.Errorf("server %s: %w", name, err)
		}
		if !validAccess(s.Access) {
			return fmt.Errorf("server %s: access is one of %s", name, strings.Join(accessLevels, ", "))
		}
		for account, level := range s.AccountAccess {
			if strings.TrimSpace(account) == "" || level == "" || !validAccess(level) {
				return fmt.Errorf("server %s: account_access gives each account one of %s", name, strings.Join(accessLevels, ", "))
			}
		}
		if s.inTask() {
			if s.URL != "" || s.Auth != nil || s.local() {
				return fmt.Errorf("server %s: a server in the task (task) has no url, auth or run", name)
			}
			if strings.TrimSpace(s.Task.Command) == "" {
				return fmt.Errorf("server %s: task needs its command", name)
			}
			if s.Access != "" || len(s.AccountAccess) > 0 || s.Grid != nil || len(s.Exceptions) > 0 ||
				len(s.AccountGrids) > 0 || len(s.PlaceGrids) > 0 || len(s.PlaceArgs) > 0 {
				return fmt.Errorf("server %s: a server in the task has no grid: it is Free or Never (task.off)", name)
			}
			continue
		}
		if s.local() {
			if s.URL != "" || s.Auth != nil {
				return fmt.Errorf("server %s: a local server (run) has no url or auth", name)
			}
			var spec map[string]any
			if json.Unmarshal(s.Run, &spec) != nil {
				return fmt.Errorf("server %s: run must be an object", name)
			}
			continue
		}
		u, err := url.Parse(s.URL)
		if s.URL == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("server %s: url (http or https), run or task is required", name)
		}
		a := s.Auth
		if a == nil {
			return fmt.Errorf(`server %s: auth is required: {"bearer_file": ...}, {"oauth": {...}}, {"connection": "<id>"} or {"none": true}`, name)
		}
		n := 0
		for _, set := range []bool{a.BearerFile != "", a.OAuth != nil, a.Connection != "", a.None} {
			if set {
				n++
			}
		}
		if n != 1 {
			return fmt.Errorf("server %s: auth is exactly one of bearer_file, oauth, connection or none", name)
		}
		if a.Connection != "" && !connectionID.MatchString(a.Connection) {
			return fmt.Errorf("server %s: auth connection is a connection's id", name)
		}
		if o := a.OAuth; o != nil {
			if o.ClientSecretFile != "" && o.ClientIDFile == "" {
				return fmt.Errorf("server %s: oauth client_secret_file needs client_id_file", name)
			}
			if o.ClientMetadata != "" {
				if m, err := url.Parse(o.ClientMetadata); err != nil || m.Scheme != "https" || m.Path == "" || m.Path == "/" {
					return fmt.Errorf("server %s: oauth client_metadata_url must be an https URL with a path", name)
				}
			}
			if o.RedirectURI != "" && !loopbackRedirect(o.RedirectURI) {
				return fmt.Errorf("server %s: oauth redirect_uri must be http://127.0.0.1:<port>/callback", name)
			}
		}
	}
	return nil // the assistants' grants are checkAssistants'
}

// loopbackRedirect accepts the redirect of a native app: http on the IPv4
// loopback, a port, and the /callback path the CLI serves.
func loopbackRedirect(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "http" && u.Hostname() == "127.0.0.1" && u.Port() != "" && u.Path == "/callback"
}

// A grant is what a task may use of the catalog: server names (all their
// tools) or server.tool, where tool may hold * globs: "github.get_*".

// checkGrant validates a grant and returns it normalized (sorted, without
// duplicates).
func (c *Config) checkGrant(grant []string) ([]string, error) {
	out := []string{}
	for _, g := range grant {
		g = strings.TrimSpace(g)
		server, _, _ := strings.Cut(g, ".")
		if _, ok := c.Servers[server]; !ok && !providedServer(server) {
			return nil, fmt.Errorf("unknown server %q (see list_tools)", server)
		}
		if err := checkGrantEntry(g); err != nil {
			return nil, err
		}
		if !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	sort.Strings(out)
	return out, nil
}

// checkGrantEntry checks the form of one grant entry: a server name, or
// server.tool with a valid glob.
func checkGrantEntry(g string) error {
	server, tool, scoped := strings.Cut(strings.TrimSpace(g), ".")
	if !serverName.MatchString(server) {
		return fmt.Errorf("%q: not a server name", g)
	}
	if scoped {
		if tool == "" {
			return fmt.Errorf("%q: a tool name or glob is required after the dot", g)
		}
		if _, err := path.Match(tool, ""); err != nil {
			return fmt.Errorf("%q: %w", g, err)
		}
	}
	return nil
}

// grantServers are the servers a grant touches.
func grantServers(grant []string) []string {
	var out []string
	for _, g := range grant {
		server, _, _ := strings.Cut(g, ".")
		if !slices.Contains(out, server) {
			out = append(out, server)
		}
	}
	sort.Strings(out)
	return out
}

// grantAllows tells whether a grant covers one tool of a server.
func grantAllows(grant []string, server, tool string) bool {
	for _, g := range grant {
		s, pattern, scoped := strings.Cut(g, ".")
		if s != server {
			continue
		}
		if !scoped {
			return true
		}
		if ok, _ := path.Match(pattern, tool); ok {
			return true
		}
	}
	return false
}

func splitGrant(s string) []string {
	var out []string
	for _, g := range strings.Split(s, ",") {
		if g != "" {
			out = append(out, g)
		}
	}
	return out
}

// claudeToolName is how Claude Code names a server's tool: characters an
// API tool name cannot hold become underscores.
func claudeToolName(server, tool string) string {
	return "mcp__" + server + "__" + badToolChars.ReplaceAllString(tool, "_")
}

var badToolChars = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// splitToolName parses mcp__<server>__<tool>; ok is false for any other name.
func splitToolName(name string) (server, tool string, ok bool) {
	rest, found := strings.CutPrefix(name, "mcp__")
	if !found {
		return "", "", false
	}
	server, tool, ok = strings.Cut(rest, "__")
	return server, tool, ok && server != "" && tool != ""
}
