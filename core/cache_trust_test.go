package main

import (
	"context"
	"testing"
)

// The brain, and what is on the Internet, get a cache of their own: a
// worker that only downloads from known sources shares the device's.
func TestTaskCacheTrust(t *testing.T) {
	c := brainCore(t, &BrainConfig{}, withGraph(t))
	ctx := context.Background()
	c.tendAssistants(ctx, "tok")
	if spec, _ := c.store.taskSpec(brainStatus(c.core).Task); !spec.Untrusted {
		t.Error("the brain shares the trusted cache")
	}
	for _, web := range []bool{false, true} {
		task, err := c.runTask(ctx, runRequest{Prompt: "count the lines", Agent: "sonnet", web: web})
		if err != nil {
			t.Fatal(err)
		}
		if spec, _ := c.store.taskSpec(task.ID); spec.Untrusted != web {
			t.Errorf("web %v: untrusted %v", web, spec.Untrusted)
		}
	}
}
