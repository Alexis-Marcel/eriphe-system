package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// agentRun is the run of a fake docker whose container is a Claude Code
// that ends each turn it is given: it records every line of its input in
// <dir>/stdin and answers with a result, in session s-1.
const agentRun = `d=$(dirname "$0")
  while IFS= read -r line; do
    printf '%s\n' "$line" >> "$d/stdin"
    echo '{"type":"result","subtype":"success","session_id":"s-1","result":"done"}'
  done`

// lifecycleDevice is a device whose docker is fakeDocker with run.
func lifecycleDevice(t *testing.T, run string) (n *device, dir string) {
	docker, dir := fakeDocker(t, run)
	root := filepath.Join(dir, "root")
	n = newDevice(options{root: root, hostRoot: root, docker: docker, image: "worker", taskNetwork: "eriphe-tasks"})
	// A stop goes on once its task is stopped (its container, the work it
	// keeps): over before the test's folders go, or it writes in them.
	t.Cleanup(n.stops.Wait)
	return n, dir
}

func eventTypes(t *Task) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var types []string
	for _, e := range t.events {
		types = append(types, e.Type)
	}
	return types
}

func lastError(t *Task) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := len(t.events) - 1; i >= 0; i-- {
		if t.events[i].Type == "error" {
			msg, _ := t.events[i].Data["message"].(string)
			return msg
		}
	}
	return ""
}

func readSaved(t *testing.T, n *device, id string) saved {
	t.Helper()
	var s saved
	raw, err := os.ReadFile(filepath.Join(n.taskDir(id), "task.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func fileLines(path string) []string {
	raw, _ := os.ReadFile(path)
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// An assigned task runs, ends its turn, gets the next message once idle,
// and goes away with its folder when eriphe-core no longer wants it.
func TestTaskLifecycle(t *testing.T) {
	n, dir := lifecycleDevice(t, agentRun)
	a := assignment{ID: "t-1", Desired: "running", Spec: TaskSpec{Runtime: "claude-code", Prompt: "hi"}}
	n.reconcile([]assignment{a})
	task := n.get("t-1")
	if task == nil {
		t.Fatal("not launched")
	}
	if task.Image != "worker" || task.Spec.Image != "worker" {
		t.Errorf("image %q, want the device's default", task.Image)
	}
	// Idle and the end of its turn looked at: a message handed before waits
	// for the next report, which no one makes here.
	waitFor(t, func() bool { return settled(task) })
	if s := readSaved(t, n, "t-1"); s.Restarts != 0 {
		t.Errorf("saved %+v", s)
	}
	if got := eventTypes(task); !slices.Contains(got, "turn_end") || got[0] != "state" {
		t.Errorf("events %v", got)
	}
	task.mu.Lock()
	sid := task.SessionID
	task.mu.Unlock()
	if sid != "s-1" {
		t.Errorf("session %q", sid)
	}

	// The next message, delivered once: assignments come again unchanged.
	a.Inbox = []inboxItem{{Seq: 1, Kind: "message", Data: map[string]any{"text": "and then?"}}}
	n.reconcile([]assignment{a})
	n.reconcile([]assignment{a})
	waitFor(t, func() bool { return len(fileLines(filepath.Join(dir, "stdin"))) == 2 })
	waitFor(t, func() bool { return task.state() == stateIdle })
	if in := fileLines(filepath.Join(dir, "stdin")); !strings.Contains(in[0], `"hi"`) || !strings.Contains(in[1], "and then?") {
		t.Errorf("agent input %q", in)
	}
	if s := readSaved(t, n, "t-1"); s.Delivered != 1 {
		t.Errorf("saved %+v, want delivered 1", s)
	}

	// No longer wanted: stopped, then forgotten with its folder.
	n.reconcile(nil)
	waitFor(t, func() bool { return task.state() == stateStopped })
	if n.get("t-1") == nil {
		t.Fatal("removed before it was over")
	}
	n.reconcile(nil)
	if n.get("t-1") != nil {
		t.Error("still there")
	}
	if _, err := os.Stat(n.taskDir("t-1")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("its folder is left: %v", err)
	}
}

// A task that ran here before resumes its session with a note to carry on;
// one without a session starts over; one restarted too often gives up.
func TestLaunchRestart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		prev  saved
		state string
		first string
	}{
		{"resumes", saved{SessionID: "s-0", Seq: 7, Delivered: 2, Restarts: 1}, stateIdle, "You were interrupted"},
		{"no session", saved{Seq: 3}, stateIdle, `"hi"`},
		{"gives up", saved{SessionID: "s-0", Restarts: maxRestarts}, stateFailed, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, dir := lifecycleDevice(t, agentRun)
			os.MkdirAll(n.taskDir("t-1"), 0o700)
			raw, _ := json.Marshal(tc.prev)
			os.WriteFile(filepath.Join(n.taskDir("t-1"), "task.json"), raw, 0o600)
			n.launch(assignment{ID: "t-1", Desired: "running", Spec: TaskSpec{Runtime: "claude-code", Prompt: "hi"}})
			task := n.get("t-1")
			waitFor(t, func() bool { return task.state() == tc.state })
			task.mu.Lock()
			restarts, seq, delivered := task.restarts, task.events[0].Seq, task.delivered
			task.mu.Unlock()
			if restarts != tc.prev.Restarts+1 || seq != tc.prev.Seq+1 || delivered != tc.prev.Delivered {
				t.Errorf("restarts %d, first seq %d, delivered %d from %+v", restarts, seq, delivered, tc.prev)
			}
			if tc.state == stateFailed {
				if !strings.Contains(lastError(task), "giving up") {
					t.Errorf("error %q", lastError(task))
				}
				return
			}
			if got := eventTypes(task); got[0] != "restart" {
				t.Errorf("events %v, want a restart first", got)
			}
			if in := fileLines(filepath.Join(dir, "stdin")); !strings.Contains(in[0], tc.first) {
				t.Errorf("first turn %q, want %q", in[0], tc.first)
			}
		})
	}
}

// A task that cannot start fails with the reason, and nothing runs.
func TestLaunchFails(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		spec     TaskSpec
		want     string
	}{
		{"bad id", "../t", TaskSpec{Runtime: "claude-code"}, "bad task or profile name"},
		{"bad profile", "t-1", TaskSpec{Runtime: "claude-code", Profile: "a/b"}, "bad task or profile name"},
		{"unknown runtime", "t-1", TaskSpec{Runtime: "nope"}, "nope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, dir := lifecycleDevice(t, agentRun)
			n.launch(assignment{ID: tc.id, Desired: "running", Spec: tc.spec})
			task := n.get(tc.id)
			waitFor(t, func() bool { return task.state() == stateFailed })
			if !strings.Contains(lastError(task), tc.want) {
				t.Errorf("error %q, want %q", lastError(task), tc.want)
			}
			if _, err := os.Stat(filepath.Join(dir, "args")); err == nil {
				t.Error("a container was run")
			}
		})
	}
}

// A task whose folder cannot be made fails.
func TestLaunchNoFolder(t *testing.T) {
	n, _ := lifecycleDevice(t, agentRun)
	os.MkdirAll(filepath.Dir(n.opt.root), 0o700)
	os.WriteFile(n.opt.root, nil, 0o600) // a file where the root should be
	n.launch(assignment{ID: "t-1", Desired: "running", Spec: TaskSpec{Runtime: "claude-code"}})
	task := n.get("t-1")
	if task.state() != stateFailed || lastError(task) == "" {
		t.Errorf("state %s, error %q", task.state(), lastError(task))
	}
}

// A task stopped before it ever ran here is reported stopped and its
// folder removed; a running one asked to stop is stopped.
func TestReconcileStopped(t *testing.T) {
	n, dir := lifecycleDevice(t, agentRun)
	os.MkdirAll(n.taskDir("t-0"), 0o700)
	n.reconcile([]assignment{{ID: "t-0", Desired: "stopped"}})
	if task := n.get("t-0"); task == nil || task.state() != stateStopped {
		t.Fatalf("got %+v", task)
	}
	if _, err := os.Stat(n.taskDir("t-0")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("its folder is left: %v", err)
	}

	a := assignment{ID: "t-1", Desired: "running", Spec: TaskSpec{Runtime: "claude-code", Prompt: "hi"}}
	n.reconcile([]assignment{a})
	task := n.get("t-1")
	waitFor(t, func() bool { return task.state() == stateIdle })
	a.Desired = "stopped"
	n.reconcile([]assignment{a})
	waitFor(t, func() bool { return task.state() == stateStopped })
	n.stops.Wait() // stopped once its agent ended; its container is stopped after
	if !slices.Contains(fileLines(filepath.Join(dir, "calls")), "stop -t 10 eriphe-task-t-1") {
		t.Errorf("calls %v", fileLines(filepath.Join(dir, "calls")))
	}
	// Stopped is no failure, and it stays known while assigned.
	n.reconcile([]assignment{a})
	if n.get("t-1") == nil || lastError(task) != "" {
		t.Errorf("error %q", lastError(task))
	}
}

// fakeSession is an agent that records what it is sent.
type fakeSession struct {
	mu   sync.Mutex
	sent []string
	err  error
}

func (s *fakeSession) run(string, io.Reader) error { return nil }

func (s *fakeSession) send(text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.sent = append(s.sent, text)
	return nil
}

func (s *fakeSession) stop() {}

// deliver answers a pending permission at once, holds a message until the
// agent is idle, and never hands the same item twice.
func TestDeliver(t *testing.T) {
	n := newDevice(options{root: t.TempDir()})
	run := &fakeSession{}
	os.MkdirAll(n.taskDir("t-1"), 0o700)
	task := &Task{ID: "t-1", State: stateRunning, dir: n.taskDir("t-1"), perms: map[string]*permission{}, run: run}
	p := &permission{ID: "p-1", answer: make(chan permAnswer, 1)}
	task.perms["p-1"] = p
	task.inbox = []inboxItem{
		{Seq: 1, Kind: "permission", Data: map[string]any{"id": "p-1", "allow": true, "message": "ok"}},
		{Seq: 2, Kind: "permission", Data: map[string]any{"id": "gone", "allow": true}}, // from before a restart
		{Seq: 3, Kind: "message", Data: map[string]any{"text": "next"}},
	}
	n.deliver(task)
	if a := <-p.answer; !a.Allow || a.Message != "ok" {
		t.Errorf("answer %+v", a)
	}
	if task.delivered != 2 || len(run.sent) != 0 {
		t.Fatalf("delivered %d, sent %v: the agent is busy", task.delivered, run.sent)
	}

	task.State = stateIdle
	run.err = errNotIdle
	n.deliver(task)
	if task.delivered != 2 {
		t.Errorf("delivered %d although the agent refused", task.delivered)
	}

	run.err = nil
	n.deliver(task)
	n.deliver(task)
	if !slices.Equal(run.sent, []string{"next"}) || task.delivered != 3 || task.state() != stateRunning {
		t.Errorf("sent %v, delivered %d, state %s", run.sent, task.delivered, task.state())
	}
	if s := readSaved(t, n, "t-1"); s.Delivered != 3 {
		t.Errorf("saved %+v", s)
	}
}

// A task without an agent yet keeps its messages.
func TestDeliverNotRunning(t *testing.T) {
	n := newDevice(options{})
	task := &Task{ID: "t-1", State: stateIdle, perms: map[string]*permission{},
		inbox: []inboxItem{{Seq: 1, Kind: "message", Data: map[string]any{"text": "hi"}}}}
	n.deliver(task)
	if task.delivered != 0 {
		t.Errorf("delivered %d", task.delivered)
	}
}

// Only what changed in a service is reported; a failed report is tried
// again, a service eriphe-core forgot is not.
func TestReportServices(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch {
		case strings.Contains(r.URL.Path, "/broken/"):
			w.WriteHeader(http.StatusInternalServerError)
		case strings.Contains(r.URL.Path, "/forgotten/"):
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	c := &coreClient{s: &state{Core: srv.URL, Name: "device-1", Secret: "s"}, http: srv.Client()}
	n := newDevice(options{})
	for _, name := range []string{"mail", "broken", "forgotten", "same"} {
		n.services[name] = &service{name: name, state: svcRunning}
	}
	n.services["same"].reported = serviceReport{State: svcRunning}

	n.reportServices(c)
	n.reportServices(c)
	mu.Lock()
	defer mu.Unlock()
	count := map[string]int{}
	for _, p := range paths {
		count[p]++
	}
	want := map[string]int{
		"/v1/device/services/mail/report":      1,
		"/v1/device/services/broken/report":    2,
		"/v1/device/services/forgotten/report": 1,
	}
	if len(count) != len(want) {
		t.Errorf("reports %v", count)
	}
	for p, c := range want {
		if count[p] != c {
			t.Errorf("%s reported %d times, want %d", p, count[p], c)
		}
	}
}

// One round of the report loop: the inbox delivered, every task and
// service reported, the machine held awake while a task works.
func TestReportOnce(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	c := &coreClient{s: &state{Core: srv.URL, Name: "device-1", Secret: "s"}, http: srv.Client()}
	root := t.TempDir()
	n := newDevice(options{root: root})
	holds := 0
	n.awake.hold = func() (func(), error) { holds++; return func() {}, nil }
	run := &fakeSession{}
	task := &Task{ID: "t-1", State: stateIdle, perms: map[string]*permission{}, run: run,
		inbox: []inboxItem{{Seq: 1, Kind: "message", Data: map[string]any{"text": "go on"}}}}
	n.adopt(task)
	n.services["mail"] = &service{name: "mail", state: svcRunning}

	n.reportOnce(c)
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(run.sent, []string{"go on"}) || task.state() != stateRunning {
		t.Errorf("sent %v, state %s", run.sent, task.state())
	}
	slices.Sort(paths)
	if !slices.Equal(paths, []string{"/v1/device/services/mail/report", "/v1/device/tasks/t-1/report"}) {
		t.Errorf("reports %v", paths)
	}
	if holds != 1 {
		t.Errorf("held %d times, want once", holds)
	}
}

// bearer adds a task's secret to its requests.
type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

// The agent asks through its task's permission endpoint, with the task's
// secret, and gets eriphe-core's answer, delivered from the inbox.
func TestPermHandler(t *testing.T) {
	n := newDevice(options{})
	task := &Task{ID: "t-1", State: stateRunning, secret: "s3cret", perms: map[string]*permission{}}
	n.adopt(task)
	mux := http.NewServeMux()
	mux.Handle("/perm/{id}/mcp", n.permHandler())
	srv := httptest.NewServer(mux)
	defer srv.Close()

	for _, tc := range []struct{ path, secret string }{{"/perm/t-1/mcp", "wrong"}, {"/perm/t-2/mcp", "s3cret"}} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+tc.path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+tc.secret)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s with %q: %s", tc.path, tc.secret, resp.Status)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "agent"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: srv.URL + "/perm/t-1/mcp", HTTPClient: &http.Client{Transport: bearer("s3cret")}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	for i, tc := range []struct {
		answer map[string]any
		want   string
	}{
		{map[string]any{"allow": true}, `{"behavior":"allow","updatedInput":{"command":"ls"}}`},
		{map[string]any{"allow": false}, `{"behavior":"deny","message":"Denied."}`},
		{map[string]any{"allow": false, "message": "Not there."}, `{"behavior":"deny","message":"Not there."}`},
	} {
		got := make(chan string, 1)
		go func() {
			text, err := callText(t, cs, "approve", map[string]any{"tool_name": "Bash", "input": map[string]any{"command": "ls"}})
			if err != nil {
				text = err.Error()
			}
			got <- text
		}()
		waitFor(t, func() bool { return task.state() == stateWaitingPermission })
		task.mu.Lock()
		var id string
		for k := range task.perms {
			id = k
		}
		tc.answer["id"] = id
		task.inbox = append(task.inbox, inboxItem{Seq: i + 1, Kind: "permission", Data: tc.answer})
		task.mu.Unlock()
		n.deliver(task)
		if text := <-got; text != tc.want {
			t.Errorf("answer %q, want %q", text, tc.want)
		}
		waitFor(t, func() bool { return task.state() == stateRunning })
	}
}

// Without its engine, a device runs none of its tasks: they wait.
func TestNoTasksWithoutEngine(t *testing.T) {
	n, dir := lifecycleDevice(t, agentRun)
	n.noEngine = true
	n.assigned([]assignment{{ID: "t-1", Desired: "running", Spec: TaskSpec{Runtime: "claude-code", Prompt: "hi"}}}, nil, nil)
	if task := n.get("t-1"); task != nil {
		t.Fatalf("launched: %+v", task)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "calls")); len(raw) != 0 {
		t.Errorf("engine called: %s", raw)
	}
	n.noEngine = false
	n.assigned([]assignment{{ID: "t-1", Desired: "running", Spec: TaskSpec{Runtime: "claude-code", Prompt: "hi"}}}, nil, nil)
	task := n.get("t-1")
	if task == nil {
		t.Fatal("not launched with its engine")
	}
	waitFor(t, func() bool { return task.state() == stateIdle })
	n.stopContainer(task)
}

// addSession is an agent that takes a message while it works (adder).
type addSession struct {
	fakeSession
	added []string
	busy  bool
}

func (s *addSession) add(text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.busy {
		return errIdle
	}
	s.added = append(s.added, text)
	return nil
}

// A "now" message reaches an agent at work at once when it takes one; one
// that does not, or an agent whose turn just ended, gets it as a new turn
// once idle, as any message.
func TestDeliverNow(t *testing.T) {
	n := newDevice(options{root: t.TempDir()})
	run := &addSession{busy: true}
	os.MkdirAll(n.taskDir("t-1"), 0o700)
	task := &Task{ID: "t-1", State: stateRunning, dir: n.taskDir("t-1"), perms: map[string]*permission{}, run: run}
	task.inbox = []inboxItem{{Seq: 1, Kind: "message", Data: map[string]any{"text": "menus in English too", "now": true}}}
	n.deliver(task)
	if !slices.Equal(run.added, []string{"menus in English too"}) || len(run.sent) != 0 || task.delivered != 1 || task.state() != stateRunning {
		t.Fatalf("added %v, sent %v, delivered %d, state %s", run.added, run.sent, task.delivered, task.state())
	}
	if len(eventsOf(task, "message_added")) != 1 {
		t.Error("no message_added event")
	}

	// Waiting for a permission, it still takes it.
	task.State = stateWaitingPermission
	task.inbox = append(task.inbox, inboxItem{Seq: 2, Kind: "message", Data: map[string]any{"text": "and a pause menu", "now": true}})
	n.deliver(task)
	if len(run.added) != 2 || task.delivered != 2 {
		t.Fatalf("while waiting for a permission: added %v, delivered %d", run.added, task.delivered)
	}

	// Its turn just ended (the session no longer busy, the device not yet
	// idle): it waits, then starts the next turn.
	run.busy = false
	task.State = stateRunning
	task.inbox = append(task.inbox, inboxItem{Seq: 3, Kind: "message", Data: map[string]any{"text": "late", "now": true}})
	n.deliver(task)
	if task.delivered != 2 || len(run.sent) != 0 {
		t.Fatalf("a message given to an agent between turns: delivered %d, sent %v", task.delivered, run.sent)
	}
	task.State = stateIdle
	n.deliver(task)
	if !slices.Equal(run.sent, []string{"late"}) || task.delivered != 3 || task.state() != stateRunning {
		t.Fatalf("sent %v, delivered %d, state %s", run.sent, task.delivered, task.state())
	}

	// An agent that takes no message while it works gets it at its turn's end.
	plain := &fakeSession{}
	other := &Task{ID: "t-2", State: stateRunning, dir: n.taskDir("t-1"), perms: map[string]*permission{}, run: plain,
		inbox: []inboxItem{{Seq: 1, Kind: "message", Data: map[string]any{"text": "more", "now": true}}}}
	n.deliver(other)
	if other.delivered != 0 || len(plain.sent) != 0 {
		t.Fatalf("delivered %d to an agent at work that takes none", other.delivered)
	}
	other.State = stateIdle
	n.deliver(other)
	if !slices.Equal(plain.sent, []string{"more"}) {
		t.Fatalf("sent %v", plain.sent)
	}
}
