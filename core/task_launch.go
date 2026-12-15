package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// A task the brain launches (run_task, #767): a node, a skill if one fits,
// and an ask, the user's words. The brain does not write the task's prompt: code builds
// it from the ask, the skill's method (its SKILL.md body, as a skill's run
// gets it), the node's surroundings (task_surroundings.go) and the standing
// worker instructions (workerVoice). The context is the graph, the method
// the skill: the brain never restates the node.
//
// A skill's declared tools, repository and model (its front matter's
// model, tools, repos, any skill: skillUses) are the launch's defaults: resources
// named by the call replace them, and an agent named wins over its model.
// Rights do not move: what the task is lent goes through its start card,
// as for any launch of the brain (task_start.go).

// launchRequest is run_task's input.
type launchRequest struct {
	Title       string        `json:"title,omitempty" jsonschema:"what the user reads, a few words in their language"`
	Ask         string        `json:"ask" jsonschema:"the user's request in their own words, whole: what they want, their reasons, examples and limits, never summed up; or « move this node forward ». Never the node's content: the task starts with its surroundings and reads the graph"`
	Skill       string        `json:"skill,omitempty" jsonschema:"an approved skill that fits (list_skills): its instructions are the task's method; the tools, repository and model it declares, the defaults (the result says what is lent)"`
	Node        string        `json:"node,omitempty" jsonschema:"the node it works in, the page of what it is for: it writes its result there, and opens a child itself for a result of its own; empty for this turn's node"`
	Resources   []ResourceRef `json:"resources,omitempty" jsonschema:"what it is lent: only what it needs, the least access; given, they replace the skill's"`
	Agent       string        `json:"agent,omitempty" jsonschema:"from list_agents; empty for the skill's model, else the default"`
	Device      string        `json:"device,omitempty" jsonschema:"empty: the scheduler chooses; a device that is off and wakeable is woken for it"`
	Permissions []string      `json:"permissions,omitempty" jsonschema:"tools on approval it may use freely until it ends, \"server.tool\" and the account after a space: asked on its start's card. Only those it will call many times; any other call is asked when it makes it"`
	// MakeSkills: the task writes the user's skills and monitors
	// (skill_maker.go).
	MakeSkills bool `json:"make_skills,omitempty" jsonschema:"true for a task that creates or changes the user's skills or monitors: it gets their tools (read them and their runs, try a monitor, propose them on cards); never otherwise"`
	// Fresh starts another task in a node where one is at work or rests
	// (task_rest.go): another subject, or other resources.
	Fresh bool `json:"fresh,omitempty" jsonschema:"start another task though one is at work or rests in the node: only for another subject, or what that one is not lent"`
	// Lead: the task the user talks with about a long work (task_lead.go).
	Lead bool `json:"lead,omitempty" jsonschema:"true for the lead of a long work the user will discuss (a game, an app, a book), in that work's node, on a strong agent: it keeps the plan and the decisions, has steps do the work and reviews them; their words reach it as they are (tell_task), and its answers them. Lend it what it must read"`
	// Contract: what must be true at the end, for a task that changes
	// something (contract.go); none for a search or a read.
	Contract *taskContract `json:"contract,omitempty" jsonschema:"for a task that changes something: what must be true at the end, with its checks; none for a read. Approval is never in it"`
}

// launchAskMax is the most runes of an ask: a request told at length fits
// whole (the longest of the owner's was 4,378), a node copied into it not.
const launchAskMax = 12000

// takenUp tells whether a launch is for the task already in its node
// (taskHere): not one that names another agent, another skill's method or
// the tools that make skills, which that task was not started with.
func (c *core) takenUp(in launchRequest, t *TaskRow) bool {
	skill := strings.TrimSpace(in.Skill)
	return (skill == "" || skill == c.taskSkill(t.ID)) && !in.MakeSkills && (strings.TrimSpace(in.Agent) == "" || in.Agent == t.Agent)
}

// launchOf is the task a launch asks for: its prompt the ask, its method
// the skill's, its resources and agent the call's, else the skill's.
func (c *core) launchOf(in launchRequest) (runRequest, error) {
	ask := strings.TrimSpace(in.Ask)
	switch {
	case ask == "":
		return runRequest{}, errors.New("ask is required: the user's request in their words, or « move this node forward »")
	case runeLen(ask) > launchAskMax:
		return runRequest{}, fmt.Errorf("an ask of %d characters: %d at most. Give the user's request, not the node: the task reads its node and the graph, and a skill gives the method", runeLen(ask), launchAskMax)
	}
	r := runRequest{Title: in.Title, Prompt: ask, Resources: in.Resources, Agent: in.Agent, Device: in.Device,
		Node: in.Node, Contract: in.Contract, Permissions: in.Permissions, makeSkills: in.MakeSkills}
	name := strings.TrimSpace(in.Skill)
	if name == "" {
		return r, nil
	}
	m, err := c.launchSkill(name)
	if err != nil {
		return runRequest{}, err
	}
	r.skill = name
	r.method = "[Your method: the user's skill « " + name + " », approved by them. Follow it for what you are asked]\n" + skillMethod(name, m)
	u := m.Uses
	if len(r.Resources) == 0 {
		for _, tool := range u.Tools {
			r.Resources = append(r.Resources, ResourceRef{Kind: resTool, Ref: tool})
		}
		// A task takes one repository: a skill that declares several lets
		// the call name the one.
		if len(u.Repos) == 1 {
			r.Resources = append(r.Resources, ResourceRef{Kind: resRepo, Ref: u.Repos[0]})
		}
	}
	// What the user approved with the skill holds for every task that
	// follows it (permissions.go).
	r.approved = c.skillPermissions(name, u)
	r.Resources = permittedTools(r.Resources, r.approved, c.isGradedAccess)
	if strings.TrimSpace(r.Agent) == "" {
		r.Agent = u.Model
	}
	return r, nil
}

// launchSkill is the approved version of the user's skill name, active
// (approved and on); an error listing the active ones otherwise.
func (c *core) launchSkill(name string) (skillManifest, error) {
	var names []string
	for _, k := range c.activeSkills() {
		if k.Name != name {
			names = append(names, k.Name)
			continue
		}
		if m, ok := c.skillManifestOf(k.Approved); ok {
			return m, nil
		}
		return skillManifest{}, fmt.Errorf("skill %q: its approved version does not read", name)
	}
	if len(names) == 0 {
		return skillManifest{}, fmt.Errorf("skill %q is not one of the user's approved skills, and none is: launch without a skill", name)
	}
	slices.Sort(names)
	return skillManifest{}, fmt.Errorf("skill %q is not one of the user's approved skills: %s", name, strings.Join(names, ", "))
}

// skillMethod is a skill as a task follows it: its name, what it is for,
// and its instructions.
func skillMethod(name string, m skillManifest) string {
	return fmt.Sprintf("Skill « %s » : %s\n\n%s", name, m.Description, m.Body)
}
