package main

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
)

// An argument that takes one of a few words lists them in its schema
// (eriphe-core's check of a do: line reads them), and each word listed
// has its words in its tool's sentence.
func TestEnumsInSchema(t *testing.T) {
	e := newEnv(t)
	cs := e.connect(t)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, tl := range res.Tools {
		props, ok := enums[tl.Name]
		if !ok {
			continue
		}
		seen++
		raw, _ := json.Marshal(tl.InputSchema)
		var sc struct {
			Required   []string `json:"required"`
			Properties map[string]struct {
				Enum []string `json:"enum"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(raw, &sc); err != nil {
			t.Fatal(err)
		}
		says, _ := tl.Meta["eriphe/says"].(map[string]any)
		values, _ := says["values"].(map[string]any)
		for prop, words := range props {
			got := sc.Properties[prop].Enum
			if len(got) != len(words) {
				t.Errorf("%s.%s lists %v, want %v", tl.Name, prop, got, words)
			}
			said, _ := values[prop].(map[string]any)
			for _, w := range got {
				if said[w] == nil {
					t.Errorf("%s.%s: %q has no words in its sentence", tl.Name, prop, w)
				}
			}
		}
		if tl.Name == "respond_event" && (!slices.Contains(sc.Required, "id") || !slices.Contains(sc.Required, "response")) {
			t.Errorf("respond_event requires %v", sc.Required)
		}
	}
	if seen != len(enums) {
		t.Errorf("%d tools list words, want %d", seen, len(enums))
	}
}

// respond_event takes exactly the words its schema lists, not the status
// a read says (accepted).
func TestRespondWords(t *testing.T) {
	listed := enums["respond_event"]["response"]
	if len(listed) != len(responseStatus) {
		t.Errorf("respond_event lists %v, takes %v", listed, responseStatus)
	}
	for _, w := range listed {
		if _, ok := responseStatus[w.(string)]; !ok {
			t.Errorf("respond_event lists %q but does not take it", w)
		}
	}
	if _, ok := responseStatus["accepted"]; ok {
		t.Error("respond_event takes accepted, a read's status")
	}
}
