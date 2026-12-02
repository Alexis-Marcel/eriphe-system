package main

import (
	"path/filepath"
	"testing"
)

// A task is inserted before its spec is written: a device that reads its
// assignments in between must not see it, or it starts it with an empty
// runtime and the task fails (two steps launched at once, the second one
// read while the first one's launch woke the device).
func TestAssignmentsWaitForTheSpec(t *testing.T) {
	store, err := openStore(filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.insertTask(&TaskRow{ID: "t-1", Device: "pc", Agent: "sonnet", Runtime: "claude-code", Prompt: "read", State: statePending}); err != nil {
		t.Fatal(err)
	}
	if a, err := store.assignments("pc"); err != nil || len(a) != 0 {
		t.Fatalf("before its spec: assignments = %+v, %v", a, err)
	}
	if err := store.setSpec("t-1", deviceTaskSpec{Runtime: "claude-code", Prompt: "read"}); err != nil {
		t.Fatal(err)
	}
	a, err := store.assignments("pc")
	if err != nil || len(a) != 1 || a[0].ID != "t-1" || a[0].Spec.Runtime != "claude-code" {
		t.Fatalf("after its spec: assignments = %+v, %v", a, err)
	}
}
