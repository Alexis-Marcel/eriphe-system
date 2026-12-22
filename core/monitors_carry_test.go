package main

import (
	"slices"
	"strconv"
	"testing"
	"time"
)

func logEntry(seq int) map[string]any {
	return map[string]any{"id": "e" + strconv.Itoa(seq), "seq": float64(seq)}
}

// A carried argument takes its value from the last look's result: a source
// that tells what came after a position loses nothing while it forgot what
// it said (restarted, moved, down), and the monitor knows nothing of it.
func TestMonitorCarriesArguments(t *testing.T) {
	c, mon, now := pollCore(t)
	mon.log = []map[string]any{logEntry(1), logEntry(2)}
	approvedMonitor(t, c, "journal", monitorSpec{Server: "monitor", Resource: "monitor://log", Every: 1,
		Cond: condNew, Path: "entries", ID: "id", Carry: map[string]string{"after": "position"}})
	lookAt(c, *now) // the baseline, read without after
	m, _ := c.monitorNamed("journal")
	if m.Look.Carried["after"] != "2" {
		t.Fatalf("carried %v", m.Look.Carried)
	}
	// The source restarts, forgetting what it told; an entry comes while
	// it was down. Read after what the last look reached, it is told.
	mon.mu.Lock()
	mon.log = append(mon.log, logEntry(3))
	mon.restarted = len(mon.log)
	mon.mu.Unlock()
	lookAt(c, now.Add(time.Minute))
	es := eventsOf(t, c, evMonitorNew)
	if len(es) != 1 || es[0].Payload["id"] != "e3" {
		t.Fatalf("events %+v", es)
	}
	mon.mu.Lock()
	read := slices.Clone(mon.logRead)
	mon.mu.Unlock()
	if !slices.Equal(read, []string{"monitor://log", "monitor://log?after=2"}) {
		t.Fatalf("read at %v", read)
	}
	// Nothing new: nothing told, the position stays.
	lookAt(c, now.Add(2*time.Minute))
	if es := eventsOf(t, c, evMonitorNew); len(es) != 1 {
		t.Fatalf("told again: %+v", es)
	}
	// A failed look keeps what it carries: the next one reads from there.
	mon.mu.Lock()
	mon.failing = true
	mon.mu.Unlock()
	lookAt(c, now.Add(3*time.Minute))
	mon.mu.Lock()
	mon.failing = false
	mon.log = append(mon.log, logEntry(4))
	mon.mu.Unlock()
	lookAt(c, now.Add(4*time.Minute))
	if es := eventsOf(t, c, evMonitorNew); len(es) != 2 || es[1].Payload["id"] != "e4" {
		t.Fatalf("after a failure: %+v", es)
	}
	m, _ = c.monitorNamed("journal")
	if m.Look.Carried["after"] != "4" {
		t.Fatalf("carried %v", m.Look.Carried)
	}
}

// A tool's carried argument is one of its arguments, args' value until a
// look read one.
func TestMonitorCarriesToolArguments(t *testing.T) {
	c, mon, now := pollCore(t)
	mon.version = "v1"
	approvedMonitor(t, c, "versions", monitorSpec{Server: "monitor", Tool: "status", Every: 1, Path: "data.state",
		Args: map[string]any{"service": "web"}, Carry: map[string]string{"service": "data.version"}})
	lookAt(c, *now)
	mon.version = "v2"
	lookAt(c, now.Add(time.Minute))
	lookAt(c, now.Add(2*time.Minute))
	mon.mu.Lock()
	got := slices.Clone(mon.services)
	mon.mu.Unlock()
	if !slices.Equal(got, []string{"web", "v1", "v2"}) {
		t.Fatalf("services sent %v", got)
	}
}

func TestMonitorCarryChecked(t *testing.T) {
	for _, carry := range []map[string]string{
		{"after": ""},
		{"after": "a[b"},
		{"bad name": "position"},
		{"a": "x", "b": "x", "c": "x", "d": "x", "e": "x"},
	} {
		s := monitorSpec{Server: "monitor", Resource: "monitor://log", Cond: condChanged, Carry: carry}
		if err := s.check(); err == nil {
			t.Errorf("carry %v passed", carry)
		}
	}
	s := monitorSpec{Server: "monitor", Resource: "monitor://log", Cond: condChanged, Carry: map[string]string{"after": " position "}}
	if err := s.check(); err != nil || s.Carry["after"] != "position" {
		t.Errorf("carry %v: %v", s.Carry, err)
	}
	fields := s.argsFields("fr")
	if len(fields) != 1 || fields[0].Name != "Repris de la réponse précédente" || fields[0].Value != "after ← position" {
		t.Errorf("card fields %+v", fields)
	}
}

func TestResourceURI(t *testing.T) {
	for _, c := range []struct {
		uri  string
		args map[string]any
		want string
	}{
		{"mail://events", nil, "mail://events"},
		{"mail://events", map[string]any{"after": "eyJh=", "n": float64(2)}, "mail://events?after=eyJh%3D&n=2"},
		{"x://y?a=1", map[string]any{"b": true}, "x://y?a=1&b=true"},
	} {
		if got := resourceURI(c.uri, c.args); got != c.want {
			t.Errorf("resourceURI(%s, %v) = %s, want %s", c.uri, c.args, got, c.want)
		}
	}
}
