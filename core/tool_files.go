package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/Alexis-Marcel/eriphe-system/core/nodefile"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A tool that takes one of the graph's files (#820): to print a node's
// PDF, to put its photo somewhere. The tool declares which of its
// arguments take a file, in its _meta (or its preset in its place,
// presets_meta.go):
//
//	"eriphe/files": ["document"]
//
// The caller (the brain, a task) gives such an argument as the id of the
// node that carries the file (nodefile's file.go). The permission card,
// the ticket and the decision log keep that short reference: proxyCall
// swaps it for the file's bytes only once the call is allowed, right
// before it goes upstream, as a data URI (data:application/pdf;base64,…),
// toolFileMax at most. Nothing here knows a tool: it reads what the tool
// declares.
//
// What goes is a file a node carries only, as the nodes' files hold it. A
// caller cannot hand bytes of its own (a data: value is refused), nor a
// path; an argument the tool did not declare is never read.
//
// An external node's file (someone else's: a file of a mail, of a channel
// the user did not trust) goes as reading that node would let it
// (#830): the call is decided on an unclean turn (decideBrainCall,
// decideTask: a Free write then needs the user's yes or a grant), and
// passing it taints the brain's turn, or the task, as node_read does.

// toolFileMax is the most bytes of a file sent to a tool, whole in one
// call.
const toolFileMax = 25 << 20

// filesMetaKey is the _meta key under which a tool names the arguments
// that take a node's file.
const filesMetaKey = "eriphe/files"

// fileArgs are the arguments of tool t (its _meta, its preset's) that
// take a node's file; none for a tool that declares none.
func (c *core) fileArgs(u *upstream, t *mcp.Tool) []string {
	if t == nil {
		return nil
	}
	var names []string
	if !metaValue(c.toolMeta(u, t), filesMetaKey, &names) {
		return nil
	}
	return names
}

// callFileArgs are the arguments that take a node's file of the catalog
// tool its Claude Code name names; none for another tool.
func (c *core) callFileArgs(claude string) []string {
	server, tool, ok := splitToolName(claude)
	if !ok {
		return nil
	}
	u := c.pool.get(server)
	if u == nil {
		return nil
	}
	return c.fileArgs(u, u.toolByClaudeName(tool))
}

// externalFiles are the nodes whose files the declared file arguments of
// a call name that are external: passing one is reading it.
func (c *core) externalFiles(names []string, input map[string]any) []string {
	var out []string
	for _, name := range names {
		ref, _ := input[name].(string)
		if id := strings.TrimSpace(ref); nodefile.IDOK(id) && c.fileNodeExternal(id) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// fileNodeExternal tells a node that may hold someone else's words, as
// node_read tells it (readNodeFor): its file is someone else's too.
func (c *core) fileNodeExternal(id string) bool {
	if c.nodes == nil {
		return false
	}
	sum, err := c.nodes.Get(id)
	if err != nil {
		return false
	}
	if sum.External {
		return true
	}
	d, err := c.nodes.Read(id, 0)
	return err == nil && nodeExternal(d.Node)
}

// filesRead taints the brain's turn, or task taskID, with the external
// nodes whose files a call passes, as reading them would.
func (c *core) filesRead(taskID string, ids []string) {
	if taskID == "" {
		return
	}
	for _, id := range ids {
		if taskID == c.brainTaskID() {
			c.turn.taint(nodeRef(id))
		} else {
			c.taskRead(taskID, nodeRef(id))
		}
	}
}

// withNodeFiles is args with each declared file argument's reference
// swapped for the file's bytes, and the external nodes among them; an
// error, in words for the caller, when one is not a node's file. args
// unchanged when the tool declares none.
func (c *core) withNodeFiles(names []string, args json.RawMessage) (json.RawMessage, []string, error) {
	if len(names) == 0 || len(args) == 0 {
		return args, nil, nil
	}
	var in map[string]any
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, nil, fmt.Errorf("arguments must be a JSON object")
	}
	external := c.externalFiles(names, in)
	changed := false
	for _, name := range names {
		v, ok := in[name]
		if !ok || v == nil {
			continue
		}
		ref, ok := v.(string)
		if !ok {
			return nil, nil, fmt.Errorf("%s takes the id of a node that carries a file", name)
		}
		uri, err := c.nodeFileURI(ref)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %v", name, err)
		}
		in[name] = uri
		changed = true
	}
	if !changed {
		return args, external, nil
	}
	out, err := json.Marshal(in)
	return out, external, err
}

// nodeFileURI is the data URI of the file the node ref names carries.
func (c *core) nodeFileURI(ref string) (string, error) {
	id := strings.TrimSpace(ref)
	if !nodefile.IDOK(id) {
		return "", fmt.Errorf("give the id of a node that carries a file, not %q", shortRef(ref))
	}
	if c.nodes == nil {
		return "", fmt.Errorf("node %s carries no file", id)
	}
	f, m, err := c.nodes.NodeFile(id)
	if err != nil {
		return "", fmt.Errorf("node %s carries no file to send: %v", id, err)
	}
	defer f.Close()
	if m.FileSize > toolFileMax {
		return "", fmt.Errorf("node %s's file is %s, past the %s a tool takes", id, humanSize(m.FileSize), humanSize(toolFileMax))
	}
	body, err := io.ReadAll(io.LimitReader(f, toolFileMax+1))
	if err != nil {
		return "", err
	}
	if len(body) > toolFileMax {
		return "", fmt.Errorf("node %s's file is past the %s a tool takes", id, humanSize(toolFileMax))
	}
	return "data:" + nodefile.FileType(m.File) + ";base64," + base64.StdEncoding.EncodeToString(body), nil
}

// shortRef is a value cut for an error's words: a caller's long data: value
// is not echoed whole.
func shortRef(s string) string {
	if len(s) > 60 {
		return s[:60] + "…"
	}
	return s
}

// fileArgsNote is what a declared argument's description says to the
// caller, in the tool's own schema.
const fileArgsNote = "A file of the graph: the id of the node that carries it; Eriphe sends the file itself."

// withFileArgsNote is a tool's input schema with each declared file
// argument's description saying how to give a node's file; schema as it is
// when the tool declares none or it does not read.
func withFileArgsNote(schema any, names []string) any {
	if len(names) == 0 {
		return schema
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return schema
	}
	var s map[string]any
	if json.Unmarshal(raw, &s) != nil {
		return schema
	}
	props, _ := s["properties"].(map[string]any)
	for _, name := range names {
		p, ok := props[name].(map[string]any)
		if !ok {
			continue
		}
		d, _ := p["description"].(string)
		if d = strings.TrimRight(strings.TrimSpace(d), "."); d != "" {
			d += ". "
		}
		p["description"] = d + fileArgsNote
	}
	return s
}
