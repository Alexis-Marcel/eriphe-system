package main

import "slices"

// The walls between tasks. An attack that matters needs the user's data and
// a way out to the Internet: no task is given both freely. What a task is
// lent says which side of the wall it is on; no model chooses it.
//
//   - inside, the default: the graph and what it is lent, no Internet. Its
//     egress rule is closed: only its model's hosts (agents_kinds.go), and
//     those of the accesses it is lent. What is on the web, it asks
//     (web_research, web_research.go).
//   - web: a research someone asked for: the Internet and the question,
//     neither the graph nor anything lent.
//   - code: a task lent a repository. Its way out is open for now: its
//     downloads are to be held to known sources.
//
// The device's egress relay holds the rule, the policy refuses the harness's
// own web tools, which run at the provider.

const (
	wallInside = "inside"
	wallWeb    = "web"
	wallCode   = "code"
)

func taskWebKey(id string) string { return "task_web:" + id }

// taskWall is the side a worker is on; "" for one with no wall: an
// assistant's task, one that could not ask for the web (no node), one whose
// agent talks to hosts eriphe-core does not know (an ACP agent's own).
func (c *core) taskWall(t *TaskRow) string {
	if t == nil || t.Kind != "worker" {
		return ""
	}
	if c.store.get(taskWebKey(t.ID)) != "" {
		return wallWeb
	}
	if slices.ContainsFunc(t.Resources, func(e ResourceRef) bool { return e.Kind == resRepo }) {
		return wallCode
	}
	if _, known := c.conf().modelHosts(t.Agent); !known || c.taskNode(t.ID) == "" {
		return ""
	}
	return wallInside
}

// taskEgress is a task's egress rule.
func (c *core) taskEgress(t *TaskRow) *deviceEgress {
	if c.taskWall(t) != wallInside {
		return defaultEgress()
	}
	hosts, _ := c.conf().modelHosts(t.Agent)
	return &deviceEgress{Closed: true, Hosts: hosts}
}

// modelHosts are the hosts an agent's model answers at, and whether they are
// known. A self-hosted server's has none: it is an endpoint (modelEndpoint).
func (c *Config) modelHosts(agent string) ([]string, bool) {
	_, a, err := c.agent(agent)
	if err != nil {
		return nil, false
	}
	k, ok := kindOf(c.Providers[a.Provider].Kind)
	if !ok || k.CustomEnv {
		return nil, false
	}
	return slices.Clone(k.Hosts), len(k.Hosts) > 0 || k.ID == selfHostedKind
}

// insideInstruction tells a task it has no Internet.
const insideInstruction = "You have no Internet, nor do the programs in your container: no page, no download, no package. What you need from the web, ask it with web_research (" + nodesServer + "): " +
	"another agent, which sees nothing of the graph, searches and reports to you with its sources. Ask precise questions, several at once when they do not depend on each other, and write what matters in your page in your own words, its sources named."

// noWebReason is why an inside task's own web tools are refused.
const noWebReason = "cette tâche n'a pas internet, demande ta recherche à web_research"
