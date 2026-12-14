package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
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

// withNodeFiles is args with each declared file argument's reference
// swapped for the file's bytes; an
// error, in words for the caller, when one is not a node's file. args
// unchanged when the tool declares none.
func (c *core) withNodeFiles(names []string, args json.RawMessage) (json.RawMessage, error) {
	if len(names) == 0 || len(args) == 0 {
		return args, nil
	}
	var in map[string]any
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, fmt.Errorf("arguments must be a JSON object")
	}
	changed := false
	for _, name := range names {
		v, ok := in[name]
		if !ok || v == nil {
			continue
		}
		ref, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%s takes the id of a node that carries a file", name)
		}
		uri, err := c.nodeFileURI(ref)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", name, err)
		}
		in[name] = uri
		changed = true
	}
	if !changed {
		return args, nil
	}
	return json.Marshal(in)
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
