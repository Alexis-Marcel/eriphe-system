package main

// What each runtime, as the device drives it, can do: the core asks the card,
// never the runtime's name. A new harness is one more entry here, and its
// name in the Runtimes of the providers it can use (agents_kinds.go). The
// card describes our adaptor, not the program alone: it changes with the
// device's code. See the study "ACP pour tous les harnais" (2026-10-27).

// How a harness takes standing instructions (a task's AppendSystemPrompt).
const (
	promptPrepended    = "prepended"    // it takes none: they are put before the task's prompt
	promptFlag         = "flag"         // Claude Code's --append-system-prompt-file
	promptDeveloper    = "developer"    // Codex's developerInstructions, on thread/start
	promptInstructions = "instructions" // a file in OpenCode's instructions
)

// How a harness takes the user's skills, mounted in the task.
const (
	skillsListed  = ""        // it loads none: they are listed in the task's instructions
	skillsLoaded  = "loaded"  // it loads them by itself
	skillsTrusted = "trusted" // … but keeps every skill off in a repository not the user's (device/skills.go)
)

type harness struct {
	MCP               bool   // takes the task's MCP servers: Eriphe's, the catalog's
	SystemPrompt      string // how it takes standing instructions: prompt*
	Streams           bool   // its text arrives while written: the brain's draft
	PDFInToolResult   bool   // a PDF a tool returns reaches the model whole
	ImageInToolResult bool   // an image a tool returns reaches the model
	BuiltinWebSearch  bool   // searches the web by itself, outside the catalog
	BuiltinWebFetch   bool   // reads a web page by itself, outside the catalog
	Resume            bool   // takes up a previous session again
	AutoModel         bool   // runs a model of its own choice when the agent names none
	ProviderModels    bool   // its model names start with the provider's (openrouter/<model>)
	ByCommand         bool   // an agent of it is its command (Agent.Command), which chooses the model
	Skills            string // how it takes the user's skills: skills*
	ModelServer       bool   // reaches a self-hosted model server by its address (Task.ModelEndpoint)
	EffortEnv         string // the variable that sets how hard it thinks (low, medium, high); "" when none does
	GuardedAPI        string // the provider API it may be held to by the device's relay: it takes the task's authority there (tested)
	Steer             bool   // takes a message while it works, at its next step (task_tell.go)
}

// harnesses by runtime. MCP for codex and opencode, and their standing
// instructions, are the device's: they reach the program with the device's
// release that sends them.
var harnesses = map[string]harness{
	// Native stream-json. A PDF is saved and read with its own Read,
	// without asking (tested with 2.1.311). A message written during a
	// turn is read at its next step (tested with 2.1.336).
	"claude-code": {MCP: true, SystemPrompt: promptFlag, Streams: true, PDFInToolResult: true, ImageInToolResult: true,
		BuiltinWebSearch: true, BuiltinWebFetch: true, Resume: true, AutoModel: true, Skills: skillsTrusted,
		EffortEnv: "CLAUDE_CODE_EFFORT_LEVEL", Steer: true, GuardedAPI: apiAnthropic},
	// Native app-server. A PDF becomes a JSON text of its bytes: it gets the text.
	"codex": {MCP: true, SystemPrompt: promptDeveloper, Streams: true, ImageInToolResult: true,
		BuiltinWebSearch: true, Resume: true, Skills: skillsTrusted},
	// ACP. A PDF is passed to the model inline. Its webfetch is built in
	// (asked for); its websearch is denied (device/runtime_opencode.go).
	"opencode": {MCP: true, SystemPrompt: promptInstructions, Streams: true, PDFInToolResult: true, ImageInToolResult: true,
		BuiltinWebFetch: true, Resume: true, ProviderModels: true, Skills: skillsLoaded, ModelServer: true},
	// Any other ACP agent, by its command (Goose, Qwen Code…). What ACP
	// itself gives, the MCP servers; nothing else is counted on: no system
	// prompt in ACP v1 (its RFD is a draft), so the instructions come first
	// in the prompt, and it cannot be the brain. Its model is its own.
	"acp": {MCP: true, SystemPrompt: promptPrepended, AutoModel: true, ByCommand: true},
	// Mistral Vibe, by ACP (device/runtime_vibe.go). No system prompt through
	// ACP either, so it cannot be the brain; its folder is never trusted,
	// so it loads no skill by itself. Its web search and page reads are
	// its own (Mistral's), each asked. Its model is an alias of its own;
	// without one, Vibe's default.
	"vibe": {MCP: true, SystemPrompt: promptPrepended, Streams: true, BuiltinWebSearch: true, BuiltinWebFetch: true,
		Resume: true, AutoModel: true},
}

// harnessOf is a runtime's card; an unknown runtime can do nothing.
func harnessOf(runtime string) harness {
	return harnesses[runtime]
}

// loadsSkills tells whether its agent loads the mounted skills by itself;
// repoSkillsOff: the task is on a repository that is not the user's.
func (h harness) loadsSkills(repoSkillsOff bool) bool {
	return h.Skills == skillsLoaded || h.Skills == skillsTrusted && !repoSkillsOff
}

// takesSystemPrompt tells whether standing instructions reach it as such,
// not only as the start of the prompt.
func (h harness) takesSystemPrompt() bool {
	return h.SystemPrompt != "" && h.SystemPrompt != promptPrepended
}

// canBeBrain tells whether the brain can run on it: the brain's tools are
// MCP servers, and its prompt standing instructions.
func (h harness) canBeBrain() bool {
	return h.MCP && h.takesSystemPrompt()
}
