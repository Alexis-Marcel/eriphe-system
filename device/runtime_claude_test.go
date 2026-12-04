package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"
)

// Lines as `claude -p --output-format stream-json --verbose
// --include-partial-messages` writes them, trimmed.
const (
	lineStart  = `{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}},"session_id":"s-1","parent_tool_use_id":null}`
	lineHi     = `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi"}},"session_id":"s-1","parent_tool_use_id":null}`
	lineThere  = `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":" there!"}},"session_id":"s-1","parent_tool_use_id":null}`
	lineInput  = `{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"command\": \"echo"}},"session_id":"s-1","parent_tool_use_id":null}`
	lineSub    = `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"subagent"}},"session_id":"s-1","parent_tool_use_id":"toolu_1"}`
	lineWhole  = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Hi there!"}]},"session_id":"s-1","parent_tool_use_id":null}`
	lineStop   = `{"type":"stream_event","event":{"type":"content_block_stop","index":0},"session_id":"s-1","parent_tool_use_id":null}`
	lineResult = `{"type":"result","subtype":"success","result":"Hi there!","session_id":"s-1"}`
)

func TestTextDelta(t *testing.T) {
	for line, want := range map[string]string{
		lineStart: "", lineHi: "Hi", lineThere: " there!", lineInput: "", lineSub: "", lineStop: "", lineWhole: "",
	} {
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatal(err)
		}
		if got := textDelta(ev); got != want {
			t.Errorf("textDelta(%s) = %q, want %q", line, got, want)
		}
	}
}

// Only a task asked to stream gets the partial messages.
func TestClaudeStreamFlag(t *testing.T) {
	n := newDevice(options{callbackURL: "http://eriphe-device:8790"})
	for _, stream := range []bool{false, true} {
		args, _ := claudeCode{}.command(n, &Task{ID: "t-1", Spec: TaskSpec{Stream: stream}})
		if got := slices.Contains(args, "--include-partial-messages"); got != stream {
			t.Errorf("stream %v: --include-partial-messages %v", stream, got)
		}
	}
}

// Eriphe's sessions never push to the account's phone nor join Remote
// Control: Eriphe decides when to tell its user.
func TestClaudeNoDevicePush(t *testing.T) {
	n := newDevice(options{callbackURL: "http://eriphe-device:8790"})
	task := &Task{ID: "t-1"}
	args, _ := claudeCode{}.command(n, task)
	if i := slices.Index(args, "--settings"); i < 0 || i+1 >= len(args) || args[i+1] != runPath(claudeSettings) {
		t.Fatalf("no --settings file: %v", args)
	}
	var settings map[string]any
	if err := json.Unmarshal(claudeCode{}.files(n, task)[claudeSettings], &settings); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"agentPushNotifEnabled", "inputNeededNotifEnabled", "remoteControlAtStartup"} {
		if settings[key] != false {
			t.Errorf("%s = %v, want false", key, settings[key])
		}
	}
}

// A persistent session takes today's prompt when resumed; the brain's
// agent keeps no memory of its own.
func TestClaudeBrainSession(t *testing.T) {
	n := newDevice(options{callbackURL: "http://eriphe-device:8790"})
	args, env := claudeCode{}.command(n, &Task{ID: "t-1", Spec: TaskSpec{Profile: "brain", NoAgentMemory: true}})
	if i := slices.Index(args, "--system-prompt-snapshot"); i < 0 || args[i+1] != "off" {
		t.Errorf("args = %v", args)
	}
	if env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" || env["CLAUDE_CODE_DISABLE_CLAUDE_MDS"] != "1" {
		t.Errorf("env = %v", env)
	}
	args, env = claudeCode{}.command(n, &Task{ID: "t-2"})
	if slices.Contains(args, "--system-prompt-snapshot") || env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "" {
		t.Errorf("a worker: %v %v", args, env)
	}
}

func (t *Task) draftNow() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.draft
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// The deltas grow the draft, reported a few at a time; the whole message
// ends it as a text event.
func TestClaudeDraft(t *testing.T) {
	var mu sync.Mutex
	pokes := 0
	task := &Task{ID: "t-1", perms: map[string]*permission{}, onChange: func() { mu.Lock(); pokes++; mu.Unlock() }}
	agentOut, fromAgent := io.Pipe()
	s := claudeCode{}.attach(task, nopCloser{io.Discard})
	done := make(chan error, 1)
	go func() { done <- s.run("hello", agentOut) }()
	say := func(line string) { fromAgent.Write([]byte(line + "\n")) }

	say(lineStart)
	say(lineHi)
	say(lineSub)
	say(lineThere)
	eventually(t, "the draft", func() bool { return task.draftNow() == "Hi there!" })
	task.mu.Lock()
	if len(task.events) != 0 {
		t.Errorf("the draft made events: %+v", task.events)
	}
	task.mu.Unlock()
	eventually(t, "the draft's report", func() bool { mu.Lock(); defer mu.Unlock(); return pokes >= 1 })

	say(lineWhole)
	say(lineStop)
	say(lineResult)
	fromAgent.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if d := task.draftNow(); d != "" {
		t.Errorf("draft after the message = %q", d)
	}
	var texts []string
	for _, e := range task.events {
		if e.Type == "text" {
			texts = append(texts, e.Data["text"].(string))
		}
	}
	if !slices.Equal(texts, []string{"Hi there!"}) {
		t.Errorf("texts = %q", texts)
	}
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

// An API error comes as the agent's text from a model of its own, and a
// result that is an error although its subtype says success: both are
// marked, so that eriphe-core never shows it as the agent's answer.
func TestClaudeAPIError(t *testing.T) {
	task := &Task{ID: "t-1", perms: map[string]*permission{}}
	agentOut, fromAgent := io.Pipe()
	s := claudeCode{}.attach(task, nopCloser{io.Discard})
	done := make(chan error, 1)
	go func() { done <- s.run("hello", agentOut) }()
	for _, line := range []string{
		`{"type":"assistant","message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: Connection refused (ECONNREFUSED)"}]},"session_id":"s-1","parent_tool_use_id":null}`,
		`{"type":"result","subtype":"success","is_error":true,"result":"API Error: Connection refused (ECONNREFUSED)","session_id":"s-1"}`,
	} {
		fromAgent.Write([]byte(line + "\n"))
	}
	fromAgent.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	text, end := eventsOf(task, "text"), eventsOf(task, "turn_end")
	if len(text) != 1 || text[0].Data["error"] != true {
		t.Errorf("text = %+v", text)
	}
	if len(end) != 1 || end[0].Data["is_error"] != true {
		t.Errorf("turn_end = %+v", end)
	}
}

// A turn's usage and cost, as Claude Code's result gives them, come with
// its end.
func TestClaudeUsage(t *testing.T) {
	task := &Task{ID: "t-1", perms: map[string]*permission{}}
	agentOut, fromAgent := io.Pipe()
	s := claudeCode{}.attach(task, nopCloser{io.Discard})
	done := make(chan error, 1)
	go func() { done <- s.run("hello", agentOut) }()
	fromAgent.Write([]byte(`{"type":"result","subtype":"success","result":"ok","session_id":"s-1","duration_ms":1234,"total_cost_usd":0.0421,` +
		`"usage":{"input_tokens":12,"output_tokens":340,"cache_creation_input_tokens":2000,"cache_read_input_tokens":15000}}` + "\n"))
	fromAgent.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	end := eventsOf(task, "turn_end")[0].Data
	u, _ := end["usage"].(map[string]any)
	if u["input_tokens"] != int64(12) || u["output_tokens"] != int64(340) || u["cache_write_tokens"] != int64(2000) ||
		u["cache_read_tokens"] != int64(15000) || end["cost_usd"] != 0.0421 || end["duration_ms"] != int64(1234) {
		t.Errorf("turn_end = %v", end)
	}
}

// A turn's context_tokens is its last main-thread call's prompt, not the
// sum its usage gives: a subagent's calls and an API error are not the
// session's.
func TestClaudeContextTokens(t *testing.T) {
	task := &Task{ID: "t-1", perms: map[string]*permission{}}
	agentOut, fromAgent := io.Pipe()
	s := claudeCode{}.attach(task, nopCloser{io.Discard})
	done := make(chan error, 1)
	go func() { done <- s.run("hello", agentOut) }()
	call := func(parent, model string, in, read, write int) string {
		return fmt.Sprintf(`{"type":"assistant","parent_tool_use_id":%s,"message":{"model":%q,"content":[],`+
			`"usage":{"input_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d}}}`+"\n", parent, model, in, read, write)
	}
	result := `{"type":"result","subtype":"success","result":"ok","usage":{"input_tokens":9,"output_tokens":1,` +
		`"cache_creation_input_tokens":5000,"cache_read_input_tokens":200000}}` + "\n"
	fromAgent.Write([]byte(call("null", "m", 3, 40000, 1000) + call("null", "m", 3, 41000, 2000) +
		call(`"toolu_1"`, "m", 3, 90000, 0) + call("null", "<synthetic>", 0, 0, 0) + result + result))
	fromAgent.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	ends := eventsOf(task, "turn_end")
	if len(ends) != 2 {
		t.Fatalf("turn_end = %v", ends)
	}
	if u := ends[0].Data["usage"].(map[string]any); u["context_tokens"] != int64(43003) {
		t.Errorf("first turn's usage = %v", u)
	}
	// A turn without an assistant message has none.
	if u := ends[1].Data["usage"].(map[string]any); u["context_tokens"] != nil {
		t.Errorf("second turn's usage = %v", u)
	}
}

// The draft goes with the report, and a new draft alone is worth one.
func TestReportDraft(t *testing.T) {
	var mu sync.Mutex
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		got = append(got, body)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	c := &coreClient{s: &state{Core: srv.URL, Name: "device-1", Secret: "s"}, http: srv.Client()}
	n := newDevice(options{})
	task := &Task{ID: "t-1", State: stateRunning}
	task.reported.state = stateRunning

	task.draft = "Hi"
	n.report(c, task)
	n.report(c, task) // nothing new
	task.draft = "Hi there"
	n.report(c, task)
	task.emit("text", map[string]any{"text": "Hi there!"})
	n.report(c, task)

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 {
		t.Fatalf("%d reports: %+v", len(got), got)
	}
	if got[0]["draft"] != "Hi" || got[1]["draft"] != "Hi there" {
		t.Errorf("drafts = %v, %v", got[0]["draft"], got[1]["draft"])
	}
	if _, ok := got[2]["draft"]; ok || len(got[2]["events"].([]any)) != 1 {
		t.Errorf("the text's report = %+v", got[2])
	}
}

// Claude Code gives back each message it reads (--replay-user-messages).
func TestClaudeReplayFlag(t *testing.T) {
	n := newDevice(options{callbackURL: "http://eriphe-device:8790"})
	if args, _ := (claudeCode{}).command(n, &Task{ID: "t-1"}); !slices.Contains(args, "--replay-user-messages") {
		t.Fatalf("args %v", args)
	}
}

// A message added while the agent works is read at its next step: the
// turn ends once, after it. One that comes as a result is written is read
// in the turn Claude Code starts for it, the same turn for eriphe-core:
// one turn_end, the tokens of both summed, the cost the last one's.
func TestClaudeAdd(t *testing.T) {
	const (
		replay = `{"type":"user","message":{"role":"user","content":"x"},"isReplay":true,"session_id":"s-1"}` + "\n"
		tool   = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"one"}]},"session_id":"s-1"}` + "\n"
	)
	result := func(out int, cost float64) string {
		return fmt.Sprintf(`{"type":"result","subtype":"success","result":"ok","session_id":"s-1","duration_ms":1000,"total_cost_usd":%v,`+
			`"usage":{"input_tokens":1,"output_tokens":%d,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}`+"\n", cost, out)
	}
	var written []string
	var wmu sync.Mutex
	stdin := nopCloser{writerFunc(func(p []byte) (int, error) {
		wmu.Lock()
		defer wmu.Unlock()
		written = append(written, string(p))
		return len(p), nil
	})}
	task := &Task{ID: "t-1", State: stateRunning, perms: map[string]*permission{}}
	agentOut, fromAgent := io.Pipe()
	s := claudeCode{}.attach(task, stdin)
	a := s.(adder)
	done := make(chan error, 1)
	go func() { done <- s.run("Run three commands", agentOut) }()
	waitFor(t, func() bool { wmu.Lock(); defer wmu.Unlock(); return len(written) == 1 })

	// Read at its next step.
	fromAgent.Write([]byte(replay + tool))
	if err := a.add("Also run echo extra"); err != nil {
		t.Fatal(err)
	}
	fromAgent.Write([]byte(replay + tool + result(300, 0.04)))
	waitFor(t, func() bool { return len(eventsOf(task, "turn_end")) == 1 })

	// Idle: it takes a turn, not an addition.
	if err := a.add("late"); !errors.Is(err, errIdle) {
		t.Fatalf("add to an idle agent: %v", err)
	}

	// Added as the result is written: the turn goes on with it.
	if err := s.send("Second job"); err != nil {
		t.Fatal(err)
	}
	task.setState(stateRunning) // as deliver does
	fromAgent.Write([]byte(replay))
	if err := a.add("one more thing"); err != nil {
		t.Fatal(err)
	}
	fromAgent.Write([]byte(result(100, 0.05)))
	time.Sleep(50 * time.Millisecond)
	if n := len(eventsOf(task, "turn_end")); n != 1 {
		t.Fatalf("the turn ended with a message unread: %d turn ends", n)
	}
	if task.state() == stateIdle {
		t.Fatal("idle with a message unread")
	}
	fromAgent.Write([]byte(replay + result(20, 0.06)))
	fromAgent.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	ends := eventsOf(task, "turn_end")
	if len(ends) != 2 {
		t.Fatalf("turn ends %v", ends)
	}
	end := ends[1].Data
	u, _ := end["usage"].(map[string]any)
	if u["output_tokens"] != int64(120) || u["input_tokens"] != int64(2) || end["cost_usd"] != 0.06 || end["duration_ms"] != int64(2000) {
		t.Errorf("merged turn_end = %v", end)
	}
}

// A Claude Code that gives no message back still ends its turns.
func TestClaudeAddNoReplay(t *testing.T) {
	task := &Task{ID: "t-1", State: stateRunning, perms: map[string]*permission{}}
	agentOut, fromAgent := io.Pipe()
	s := claudeCode{}.attach(task, nopCloser{io.Discard})
	done := make(chan error, 1)
	go func() { done <- s.run("hello", agentOut) }()
	waitFor(t, func() bool { return s.(adder).add("more") == nil })
	fromAgent.Write([]byte(lineResult + "\n"))
	fromAgent.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(eventsOf(task, "turn_end")) != 1 {
		t.Fatal("the turn never ended")
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
