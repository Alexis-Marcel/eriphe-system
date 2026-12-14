package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// The device keeps its tasks in line with what eriphe-core wants, like a
// kubelet: it watches its assignments, starts or stops containers to match,
// delivers each task's inbox to its agent, and reports state and events.
// A task's folder (<root>/tasks/<id>) keeps its workspace, its agent's config
// and task.json, so after a restart of the device or of the machine the task
// comes back and resumes its session.

const maxRestarts = 3

// assignment is one task as eriphe-core wants it.
type assignment struct {
	ID      string      `json:"id"`
	Desired string      `json:"desired"` // running or stopped
	Spec    TaskSpec    `json:"spec"`
	Inbox   []inboxItem `json:"inbox"`
}

type inboxItem struct {
	Seq  int            `json:"seq"`
	Kind string         `json:"kind"` // message (now: for an agent at work) or permission
	Data map[string]any `json:"data"`
}

// saved is what a task's folder remembers between runs.
type saved struct {
	SessionID string `json:"session_id,omitempty"`
	Seq       int    `json:"seq"`
	Delivered int    `json:"delivered"`
	Restarts  int    `json:"restarts"`
	Checks    int    `json:"check_rounds,omitempty"` // failed checks sent back (turnend.go)
}

type coreClient struct {
	s    *state
	http *http.Client
}

func (c *coreClient) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, _ := json.Marshal(in)
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.s.base()+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.s.Secret)
	req.Header.Set("Eriphe-Device", c.s.Name)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return errUnknownTask
	}
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return fmt.Errorf("%s %s: %s %s", method, path, resp.Status, bytes.TrimSpace(msg))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

var errUnknownTask = errors.New("eriphe-core does not know this task")

// sync runs the watch loop and the report loop until the process ends.
func (n *device) sync(s *state) {
	c := &coreClient{s: s, http: s.longClient()}
	if !n.noEngine {
		n.removeStrayContainers()
		n.removeStrayServices()
	}
	go n.reportLoop(c)
	var rev int64
	backoff := time.Second
	for {
		var out struct {
			Rev      int64               `json:"rev"`
			Tasks    []assignment        `json:"tasks"`
			Services []serviceAssignment `json:"services"`
			Update   *updateRequest      `json:"update"`  // none when no update is asked
			Prepare  *prepareSpec        `json:"prepare"` // what to have ready (inject.go)
		}
		err := c.do(context.Background(), http.MethodGet, fmt.Sprintf("/v1/device/assignments?rev=%d&wait=30", rev), nil, &out)
		if err != nil {
			log.Printf("assignments: %v; retrying in %s", err, backoff)
			time.Sleep(backoff)
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		backoff = time.Second
		rev = out.Rev
		n.assigned(out.Tasks, out.Services, out.Prepare)
		if n.upd.request(out.Update) {
			n.poke()
		}
	}
}

// assigned makes the device match what eriphe-core assigns it. Without its
// engine, it runs nothing: with what it would need of the engine unknown
// (its networks, its cache), a task could start where it should not. The
// tasks wait, assigned, until the device starts again with its engine.
func (n *device) assigned(tasks []assignment, services []serviceAssignment, prep *prepareSpec) {
	if n.noEngine {
		waiting := 0
		for _, a := range tasks {
			if a.Desired == "running" {
				waiting++
			}
		}
		if waiting != n.waiting {
			log.Printf("no container engine: %d task(s) wait for it", waiting)
			n.waiting = waiting
		}
		return
	}
	n.reconcile(tasks)
	n.reconcileServices(services)
	n.wanted(prep)
}

// removeStrayContainers removes task containers left by a previous run of
// the device: their agent lost its connection, the tasks start again.
func (n *device) removeStrayContainers() {
	n.removeLabelled("eriphe.task")
}

// reconcile makes the local tasks match the assignments.
func (n *device) reconcile(list []assignment) {
	wanted := map[string]bool{}
	for _, a := range list {
		wanted[a.ID] = true
		t := n.get(a.ID)
		switch {
		case t == nil && a.Desired == "running":
			n.launch(a)
		case t == nil:
			// Stopped before it ever ran here: say so, and forget it.
			n.removeDir(a.ID)
			n.adopt(&Task{ID: a.ID, State: stateStopped, perms: map[string]*permission{}})
		case a.Desired == "stopped" && !finished(t.state()):
			n.stopLater(t)
		}
		if t := n.get(a.ID); t != nil {
			t.mu.Lock()
			t.inbox = a.Inbox
			if a.Spec.Egress != nil {
				t.sources = a.Spec.Egress.Sources
			}
			t.mu.Unlock()
			n.deliver(t)
		}
	}
	// What eriphe-core no longer wants: stop it, and once it is over and
	// reported, remove it and its folder.
	n.mu.Lock()
	var gone []*Task
	for id, t := range n.tasks {
		if !wanted[id] {
			gone = append(gone, t)
		}
	}
	n.mu.Unlock()
	for _, t := range gone {
		if !finished(t.state()) {
			n.stopLater(t)
			continue
		}
		n.mu.Lock()
		delete(n.tasks, t.ID)
		n.mu.Unlock()
		n.removeDir(t.ID)
	}
}

func (n *device) taskDir(id string) string { return filepath.Join(n.opt.root, "tasks", id) }

func (n *device) removeDir(id string) {
	if validName(id) {
		os.RemoveAll(n.taskDir(id))
	}
}

func (n *device) adopt(t *Task) {
	t.onChange = n.poke
	n.mu.Lock()
	n.tasks[t.ID] = t
	n.mu.Unlock()
	n.poke()
}

// launch starts an assigned task, or restarts it from its folder if it ran
// here before.
func (n *device) launch(a assignment) {
	spec := a.Spec
	if spec.Image == "" {
		spec.Image = n.opt.image
	}
	t := &Task{ID: a.ID, Spec: spec, Runtime: spec.Runtime, Image: spec.Image, State: stateRunning,
		Created: time.Now(), dir: n.taskDir(a.ID), secret: newID() + newID(), perms: map[string]*permission{}}
	first := spec.Prompt
	var prev saved
	if raw, err := os.ReadFile(filepath.Join(t.dir, "task.json")); err == nil && json.Unmarshal(raw, &prev) == nil {
		t.SessionID, t.seq, t.delivered, t.restarts = prev.SessionID, prev.Seq, prev.Delivered, prev.Restarts+1
		t.checkRounds = prev.Checks
		t.reported.delivered = prev.Delivered
		first = "You were interrupted: the machine or eriphe-device restarted. Check where you were and carry on with the task."
		if t.SessionID == "" {
			first = spec.Prompt // it never got as far as a session: start over
		}
	}
	if !validName(a.ID) || (spec.Profile != "" && !validName(spec.Profile)) {
		t.State = stateFailed
		n.adopt(t)
		t.emit("error", map[string]any{"message": "bad task or profile name"})
		return
	}
	n.adopt(t)
	if t.restarts > maxRestarts {
		t.emit("error", map[string]any{"message": fmt.Sprintf("restarted %d times, giving up", maxRestarts)})
		t.setState(stateFailed)
		return
	}
	if err := os.MkdirAll(t.dir, 0o700); err != nil {
		t.emit("error", map[string]any{"message": err.Error()})
		t.setState(stateFailed)
		return
	}
	t.save()
	if t.restarts > 0 {
		t.emit("restart", map[string]any{"restarts": t.restarts})
	}
	t.emit("state", map[string]any{"state": stateRunning})
	// In the background: its agent may have to be downloaded first.
	go func() {
		if err := n.startContainer(t, first); err != nil {
			t.emit("error", map[string]any{"message": err.Error()})
			t.setState(stateFailed)
		}
	}()
}

// save writes what the task must remember if it has to restart.
func (t *Task) save() {
	if t.dir == "" {
		return
	}
	t.mu.Lock()
	s := saved{SessionID: t.SessionID, Seq: t.seq, Delivered: t.delivered, Restarts: t.restarts, Checks: t.checkRounds}
	t.mu.Unlock()
	raw, _ := json.Marshal(s)
	os.WriteFile(filepath.Join(t.dir, "task.json"), raw, 0o600)
}

// deliver hands the task's inbox to its agent, in order: an answer to a
// pending permission, or a message once the agent's turn is over.
func (n *device) deliver(t *Task) {
	t.delivery.Lock()
	defer t.delivery.Unlock()
	t.mu.Lock()
	items, delivered, run := t.inbox, t.delivered, t.run
	t.mu.Unlock()
	for _, it := range items {
		if it.Seq <= delivered {
			continue
		}
		switch it.Kind {
		case "permission":
			id, _ := it.Data["id"].(string)
			allow, _ := it.Data["allow"].(bool)
			msg, _ := it.Data["message"].(string)
			t.mu.Lock()
			p := t.perms[id]
			t.mu.Unlock()
			// A request from before a restart is gone: its answer is dropped.
			if p != nil {
				p.answer <- permAnswer{Allow: allow, Message: msg}
			}
		case "message":
			text, _ := it.Data["text"].(string)
			// now: a message for an agent at work, which it reads at its
			// next step if its session takes one (adder); else, or once its
			// turn is over, it waits for the turn's end as any message.
			if now, _ := it.Data["now"].(bool); now && run != nil {
				if a, ok := run.(adder); ok && t.state() != stateIdle {
					err := a.add(text)
					if err == nil {
						t.emit("message_added", map[string]any{"text": text})
						break
					}
					if !errors.Is(err, errIdle) {
						return
					}
				}
			}
			if run == nil || t.state() != stateIdle || t.busyFinishing() {
				return // the agent is busy: later
			}
			// skip_checks: a turn that changes nothing (its receipt asked
			// again) is not checked again (turnend.go).
			skip, _ := it.Data["skip_checks"].(bool)
			checks, fixed := messageChecks(it.Data)
			t.mu.Lock()
			t.skipChecks = skip
			if fixed {
				// The brain fixed the contract's checks: the next turn's end
				// runs these, and a failure before them does not count.
				t.Spec.Checks, t.lastFailure = checks, ""
			}
			t.mu.Unlock()
			if err := run.send(text); err != nil {
				return
			}
			t.setState(stateRunning)
		}
		delivered = it.Seq
		t.mu.Lock()
		t.delivered = delivered
		t.mu.Unlock()
		t.save()
		n.poke()
	}
}

// reportLoop sends what changed in each task to eriphe-core, and delivers
// what had to wait for the end of a turn.
func (n *device) reportLoop(c *coreClient) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-n.kick:
		case <-tick.C:
		}
		n.reportOnce(c)
	}
}

// reportOnce delivers and reports what changed in every task and service,
// then lets the updater and the machine's sleep know how busy it is.
func (n *device) reportOnce(c *coreClient) {
	n.mu.Lock()
	list := make([]*Task, 0, len(n.tasks))
	for _, t := range n.tasks {
		list = append(list, t)
	}
	n.mu.Unlock()
	for _, t := range list {
		n.deliver(t)
		n.report(c, t)
	}
	n.reportServices(c)
	n.upd.handOver(n.running())
	n.awake.set(n.working())
}

func (n *device) report(c *coreClient, t *Task) {
	t.mu.Lock()
	events := append([]Event(nil), t.events...)
	r := struct {
		State     string  `json:"state"`
		SessionID string  `json:"session_id,omitempty"`
		Events    []Event `json:"events"`
		Delivered int     `json:"delivered"`
		Draft     string  `json:"draft,omitempty"` // the text being written, after the events
	}{t.reportedState(), t.SessionID, events, t.delivered, t.draft}
	same := len(events) == 0 && r.State == t.reported.state && r.SessionID == t.reported.session &&
		r.Delivered == t.reported.delivered && r.Draft == t.reported.draft
	t.mu.Unlock()
	if same {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := c.do(ctx, http.MethodPost, "/v1/device/tasks/"+t.ID+"/report", r, nil)
	if errors.Is(err, errUnknownTask) {
		// eriphe-core forgot it: nothing to keep.
		n.stopLater(t)
		return
	}
	if err != nil {
		log.Printf("report %s: %v", t.ID, err)
		return
	}
	t.mu.Lock()
	t.events = t.events[len(events):]
	t.reported.state, t.reported.session, t.reported.delivered, t.reported.draft = r.State, r.SessionID, r.Delivered, r.Draft
	t.mu.Unlock()
	t.save()
}
