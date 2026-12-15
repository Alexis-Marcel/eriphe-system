package main

import "slices"

// The walls between tasks. An attack that matters needs the user's data and
// a way out to the Internet: no task is given both freely. What a task is
// lent says which side of the wall it is on; no model chooses it.
//
//   - inside, the default: the graph and what it is lent, no Internet. Its
//     egress rule is closed: only its model's hosts (agents_kinds.go), and
//     those of the accesses it is lent, with where their programs are
//     downloaded from (Access.Downloads). What is on the web, it asks
//     (web_research, web_research.go).
//   - web: a research someone asked for: the Internet and the question,
//     neither the graph nor anything lent.
//   - code: a task lent a repository. Inside too, and it downloads from known
//     sources (task_sources.go): fetches, never sends.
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
	if _, known := c.conf().modelHosts(t.Agent); !known || c.taskNode(t.ID) == "" {
		return ""
	}
	if slices.ContainsFunc(t.Resources, func(e ResourceRef) bool { return e.Kind == resRepo }) {
		return wallCode
	}
	return wallInside
}

// offline tells whether a task has no Internet of its own.
func (c *core) offline(t *TaskRow) bool {
	w := c.taskWall(t)
	return w == wallInside || w == wallCode
}

// taskEgress is a task's egress rule.
func (c *core) taskEgress(t *TaskRow) *deviceEgress {
	if !c.offline(t) {
		return defaultEgress()
	}
	hosts, _ := c.conf().modelHosts(t.Agent)
	e := &deviceEgress{Closed: true, Hosts: hosts}
	if k, a := c.conf().agentKind(t.Agent); harnessOf(a.Runtime).GuardedAPI == k.API && k.API != "" && len(hosts) == 1 {
		e.Hosts, e.Model = nil, &deviceEgressModel{Host: hosts[0], API: k.API, KeyEnv: k.Env}
	}
	e.Sources = c.taskSources(t)
	if c.taskWall(t) == wallCode {
		e.Hosts = append(e.Hosts, tunnelSources...)
	}
	return e
}

// agentKind is an agent and its provider's kind.
func (c *Config) agentKind(agent string) (providerKind, Agent) {
	_, a, err := c.agent(agent)
	if err != nil {
		return providerKind{}, Agent{}
	}
	k, _ := kindOf(c.Providers[a.Provider].Kind)
	return k, a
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

// codeInstruction is insideInstruction for a task lent a repository.
const codeInstruction = "You have no Internet, but for downloads: packages and code come from their usual sources (npm, PyPI, Go, crates.io, Debian and the like, and git over HTTPS), fetched only, nothing is sent there. " +
	"A download refused because its host is not a known source: ask_source (" + nodesServer + ") asks the user for it; go on meanwhile. To read a page or look something up, web_research (" + nodesServer + "): " +
	"another agent, which sees nothing of the graph nor of the code, searches and reports to you with its sources."

// noWebReason is why a task's own web tools are refused.
const noWebReason = "cette tâche n'a pas internet, demande ta recherche à web_research"
