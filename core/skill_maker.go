package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Making a skill is a task's work (#844). The brain orchestrates: when the
// user asks for a behaviour, or for a skill or a monitor to change, it
// launches a task with make_skills (run_task), and that task reads the
// skills and what their runs did, tries a monitor and proposes the skill
// and its monitor; the brain answers in one line. Writing a skill means
// writing its whole method, the long writing the brain's budget keeps for
// tasks (brain_budget.go).
//
// The tools come only to a task the brain launched with make_skills: never
// to a skill's run, which works unattended on what arrives, nor to a step.
// What they write changes nothing before the user's yes: each proposal
// waits on its card, as a version the user uploads would, in the node the
// task works for, and the brain is told by an event of the task's node.  A try reads only what the task
// is lent.

// skillMakerInstruction is what a task that makes skills is told.
const skillMakerInstruction = "You may write the user's skills and monitors, with the tools of " + nodesServer + ": list_skills, read_skill, skill_runs and monitors read what exists and what it did; write_skill proposes a skill, or a new version of one (its whole instructions), with the monitor its when keys on if it is new; write_monitor proposes a monitor alone, or a change of one; try_monitor tries one first. Read the skill and its runs before changing it, try a monitor before proposing it (not a read on approval: propose it directly), and propose once. What the user said a skill may do without asking goes in its permissions, tool by tool: never more than they said, and say it in your node. Nothing runs before the user's yes on its card: say in your node what you proposed and why, and never call it in force."

func taskMakesSkillsKey(task string) string { return "task_make_skills:" + task }

// taskMakesSkills tells whether task was launched to make skills.
func (c *core) taskMakesSkills(task string) bool { return c.store.get(taskMakesSkillsKey(task)) != "" }

// taskRaise is how a task's proposal waits: its card raised by the task,
// linked to the node it works for (where the user asked for it; its own
// node when it has none) and shown at once, and the brain told by an event
// of the task's node. It gives the card's ref.
func (c *core) taskRaise(task string) func(kind string, id int64) string {
	return func(kind string, id int64) string {
		ref := proposalRef(kind, id)
		c.cardRaisedBy(ref, c.taskAuthor(task))
		source := "task:" + task
		if launch := c.launchNode(nodeWriter{task: task, node: c.taskNode(task)}); launch != "" {
			source = refNode + ":" + launch
		}
		c.cardNow(kind, id, "", source)
		// Code's words only: the task's are on the card.
		c.nodeEvent(c.taskNode(task), fmt.Sprintf("La tâche propose %s (carte %s) : rien ne change avant le oui de l'utilisateur sur sa carte.", proposedWords(kind), ref), false)
		return ref
	}
}

func proposedWords(kind string) string {
	if kind == cardMonitor {
		return "une surveillance"
	}
	return "un skill"
}

// registerSkillMakerTools gives a task that makes skills their tools, on
// its eriphe-nodes.
func registerSkillMakerTools(s *mcp.Server, c *core, task string, grant []string, lent []ResourceRef) {
	registerSkillTools(s, c)    // list_skills, read_skill
	registerSkillRunsTool(s, c) // skill_runs (skill_report.go)
	registerMonitorTools(s, c)  // monitors
	raise := c.taskRaise(task)
	tool(s, "write_skill", "Propose one of the user's skills, or a new version of one: know-how followed when asked, or, with when, run by itself as a task in the background, on events or at times, in a node of its own or in its home node, which it maintains. Nothing runs before the user's yes on its card; a version you propose replaces one still waiting. Its runs never talk to the user: a run's last message notifies only when its receipt weighs it (attention, 1 to 5). A skill that keeps a page proposes its actions as do: lines written where the user should see them (page_format), so its tools include those they name; a call kept for a yes is a permission question, not a way to propose.",
		func(ctx context.Context, in writeSkillIn) (map[string]any, error) {
			return c.writeSkill(in, raise)
		})
	tool(s, "write_monitor", "Propose a monitor, or a change of one: eriphe-core calls one read-only tool (or reads a resource) at an interval, without a model, and writes an event keyed by its name: monitor.changed, monitor.new (a new item of a list), monitor.crossed (a number past a limit, and back), monitor.failed then monitor.recovered. It only detects: a skill reacts (write_skill's when). For a tool that does not tell by itself, never a timed skill that calls it. Mail arrived and gone: resource mail://events, cond new, path events, id id, carry {\"after\": \"position\"} (so an arrival while it was down is not lost), one event per message arrived in or gone from the inbox, a skill tells which by its kind (added, gone); invitations: calendar://invitations, path invitations. Nothing looks before the user's yes on its card, which also approves a read on approval for its arguments, at every look.",
		func(ctx context.Context, in writeMonitorIn) (map[string]any, error) {
			spec, err := in.spec()
			if err != nil {
				return nil, err
			}
			return c.writeMonitor(in.Name, spec, raise)
		})
	tool(s, "try_monitor", "Try a monitor once, writing nothing: one of the user's by name, or a draft as write_monitor's, of a tool or a server you are lent. It says what its path extracts, or why not; a read on approval is not tried before the user's yes (propose it); for changed, moves_by_itself says the value moves on its own (a time in the path).",
		func(ctx context.Context, in tryMonitorIn) (map[string]any, error) {
			return c.tryMonitorSaid(ctx, task, grant, lent, strings.TrimSpace(in.Name), monitorSpec{Way: wayPoll, Server: in.Server, Tool: in.Tool, Resource: in.Resource, Args: in.Args, Carry: in.Carry,
				Cond: strings.TrimSpace(in.Cond), Path: in.Path, ID: in.ID, Above: in.Above, Below: in.Below})
		})
}
