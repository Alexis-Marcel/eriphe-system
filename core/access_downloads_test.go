package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// A task with no Internet downloads the programs of the accesses it is
// lent, from where they say, and nothing else.
func TestAccessDownloads(t *testing.T) {
	c := nodeCore(t)
	task, _ := startInNode(t, c, runRequest{Title: "Cluster", Prompt: "Look."})
	if e := c.taskEgress(task); !e.Closed || len(e.Sources) > 0 || c.downloads(task) {
		t.Fatalf("a task lent nothing: %+v", e)
	}
	if _, err := c.askSource(task.ID, askSourceIn{Host: "downloads.example.org"}); err == nil {
		t.Fatal("a task that downloads nothing asked for a source")
	}
	p, _ := accessPresetOf("kubernetes")
	a := p.Access
	a.Hosts = []string{"k8s.example.com:6443"}
	if err := c.putAccess(putCreate, "cluster", a, accessSecret); err != nil {
		t.Fatal(err)
	}
	lent := *task
	lent.Resources = []ResourceRef{{Kind: resAccess, Ref: "cluster"}}
	e := c.taskEgress(&lent)
	if c.taskWall(&lent) != wallInside || !e.Closed || !slices.Equal(e.Sources, []string{"dl.k8s.io"}) {
		t.Fatalf("lent the access: %s %+v", c.taskWall(&lent), e)
	}
	if !c.downloads(&lent) {
		t.Fatal("it cannot ask for another source")
	}
	if words := c.accessInstructions(lent.Resources); !strings.Contains(words, "download it from dl.k8s.io") {
		t.Fatalf("it is not told: %s", words)
	}
}

// Every preset with a command line says where it comes from, not on its own
// hosts (the access would take the download), and leaves no example host to
// save by mistake.
func TestPresetDownloads(t *testing.T) {
	for _, p := range accessPresets {
		if len(p.Access.Downloads) == 0 {
			t.Errorf("%s: its program comes from nowhere", p.ID)
		}
		for _, h := range p.Access.Hosts {
			if strings.Contains(h, "example") {
				t.Errorf("%s: an example host, %s", p.ID, h)
			}
			for _, d := range p.Access.Downloads {
				host, _, _ := strings.Cut(d, "/")
				own, _ := accessTarget(h)
				if targetMatches(own, host+":443") {
					t.Errorf("%s: %s is one of its own hosts", p.ID, d)
				}
			}
		}
	}
}

func TestAccessDownloadsCheck(t *testing.T) {
	base := Access{Secret: "vault:x", Hosts: []string{"api.example.org"}, Env: "API_TOKEN"}
	for d, ok := range map[string]bool{"downloads.example.org": true, "downloads.example.org/tool/": true,
		"https://downloads.example.org": false, "*.example.org": false, "localhost": false, "downloads.example.org/../x": false} {
		a := base
		a.Downloads = []string{d}
		if err := a.check("tool"); (err == nil) != ok {
			t.Errorf("%s: %v", d, err)
		}
	}
	// Neither a variable nor a file: the form says to start from a preset.
	a := base
	a.Env = ""
	var ce *catalogError
	if err := a.check("tool"); !errors.As(err, &ce) || ce.Key != "lent.err.noenv" {
		t.Errorf("nothing holds the placeholder: %v", err)
	}
}
