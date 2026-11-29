package main

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// makerTask is the task the tests' writes and tries of skills and monitors
// are made by: a task that makes skills (skill_maker.go), lent the fake
// monitor server.
const makerTask = "maker"

// makerGrant is what makerTask is lent.
var makerGrant = []string{"monitor"}

// callMaker calls one of the tools of a task that makes skills, as task
// lent grant: its result, and whether it is an error.
func callMaker(t *testing.T, c *core, task string, grant []string, name string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := makerServer(c, task, grant).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	raw, _ := json.Marshal(res.StructuredContent)
	json.Unmarshal(raw, &out)
	if res.IsError && len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			out = map[string]any{"error": tc.Text}
		}
	}
	return out, res.IsError
}

// makerRefusal is the error's text of makerTask's call, "" when it ran.
func makerRefusal(t *testing.T, c *core, name string, args map[string]any) string {
	t.Helper()
	out, isErr := callMaker(t, c, makerTask, makerGrant, name, args)
	if !isErr {
		return ""
	}
	return fmt.Sprint(out["error"])
}

// makerServer is a server of the tools of a task that makes skills.
func makerServer(c *core, task string, grant []string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: nodesServer, Version: version}, nil)
	registerSkillMakerTools(s, c, task, grant)
	return s
}

// tryMonitor is makerTask's try_monitor.
func tryMonitor(t *testing.T, c *core, args map[string]any) (map[string]any, bool) {
	t.Helper()
	return callMaker(t, c, makerTask, makerGrant, "try_monitor", args)
}

// proposeMonitor is makerTask's write_monitor, tainted as given.
func (c *core) proposeMonitor(name string, s monitorSpec, tainted []string) (map[string]any, error) {
	return c.writeMonitor(name, s, tainted, c.taskRaise(makerTask))
}

// proposeSkill is makerTask's write_skill, tainted as given.
func (c *core) proposeSkill(in writeSkillIn, tainted []string) (map[string]any, error) {
	return c.writeSkill(in, tainted, c.taskRaise(makerTask))
}

// makerFor launches, as the brain does, a task that makes skills for node,
// lent the fake monitor server: its id.
func makerFor(t *testing.T, c *core, node string) string {
	t.Helper()
	task, _ := launched(t, c, map[string]any{"title": "Écrire le skill", "ask": "Propose le skill qui tient ce nœud.", "node": node,
		"make_skills": true, "resources": []any{map[string]any{"kind": "tool", "ref": "monitor"}}})
	return task.ID
}

// turnSkill is write_skill's proposal raised as the brain's turn raises
// its cards (cardProposed): for tests of how a turn's card waits.
func (c *core) turnSkill(in writeSkillIn) (map[string]any, error) {
	return c.writeSkill(in, nil, c.cardProposed)
}

// turnMonitor is write_monitor's proposal raised as the brain's turn
// raises its cards (cardProposed).
func (c *core) turnMonitor(name string, s monitorSpec) (map[string]any, error) {
	return c.writeMonitor(name, s, nil, c.cardProposed)
}
