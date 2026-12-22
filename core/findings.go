package main

import (
	"errors"
	"fmt"
	"strings"
)

// A finding is what a skill's run found that the user may want to know,
// handed to the conductor (conductor.go) instead of kept on a page they
// would have to visit. A run only says it: it opens no subject, orders
// none, lights no node and sends nothing. The conductor puts together the
// findings of every run, and decides what reaches the user.

const (
	findingTextMax = 4000 // runes
	findingsMax    = 20   // in one call
)

// foundInstruction is what a run is told when the conductor works, after
// attentionInstruction.
const foundInstruction = "Whatever the skill's instructions say, a page is not where the user learns something: they see one subject at a time, prepared from what you hand over with found. " +
	"One entry for each thing that matters by itself (someone waits for an answer, a deadline, a change they must know of), with all that is needed to show it and decide on it; " +
	"one single entry for all that is only to be tidied or glanced at, grouped, with how many and which. " +
	"The tool stays where the truth is: do not copy its lists into the graph, write there only what lasts (a decision, a commitment, a fact worth keeping). " +
	"found sends nothing: what must reach the user away from their screen is still drawn with draw_attention too, as said above, on the node of what it is about. Nothing worth it: call neither."

const foundText = "Hand over what this run found that the user may want to know, all in one call: it is sorted with what other runs found, and prepared for them. Nothing is shown or sent by this call. ref names the thing itself, the same at every run, so that one thing is never told twice."

type finding struct {
	Title  string `json:"title" jsonschema:"what it is, a few words in the user's language"`
	Text   string `json:"text" jsonschema:"all that is needed to show it and decide on it, without opening anything: the facts, the exact words when they matter, who wrote them, what is not verified"`
	Weight int    `json:"weight" jsonschema:"4 needs the user now, 3 matters today, 2 a glance, 1 background"`
	Ref    string `json:"ref,omitempty" jsonschema:"the thing itself, kind:id, the same at every run (mail:<id>, pr:<owner>/<repo>#<n>, event:<id>); none for the entry that groups what is only to be tidied"`
}

type foundIn struct {
	Findings []finding `json:"findings"`
}

func (f *finding) check() error {
	f.Title, f.Text, f.Ref = oneLine(strings.TrimSpace(f.Title)), strings.TrimSpace(f.Text), strings.TrimSpace(f.Ref)
	kind, _, _ := strings.Cut(f.Ref, ":")
	switch {
	case f.Title == "" || f.Text == "":
		return errors.New("a finding has a title and a text")
	case len([]rune(f.Text)) > findingTextMax:
		return fmt.Errorf("%q: %d characters at most", truncate(f.Title, 60), findingTextMax)
	case f.Weight < 1 || f.Weight >= weightInterrupts:
		return errors.New("weight is 1 to 4: what is urgent is drawn with draw_attention, 5")
	case len(f.Ref) > signalRefMax:
		return fmt.Errorf("%q: its ref is too long: one thing's id, none for a group", truncate(f.Title, 60))
	case f.Ref != "" && !validSubjectRef(f.Ref):
		return errors.New("a ref is kind:id, on one line")
	case kind == refCard || kind == "perm":
		return errors.New("what waits for a yes is handed over by itself: leave it out")
	}
	return nil
}

// found hands a run's findings to the conductor: all of them, or none when
// one is of a bad form. One already told in the same words is not told again.
func (c *core) found(r *skillRun, in foundIn) (map[string]any, error) {
	if !c.conducts() {
		return nil, errors.New("nobody sorts findings now: write it in your node, then draw_attention")
	}
	if len(in.Findings) == 0 || len(in.Findings) > findingsMax {
		return nil, fmt.Errorf("1 to %d findings: group what is only to be tidied", findingsMax)
	}
	for i := range in.Findings {
		if err := in.Findings[i].check(); err != nil {
			return nil, err
		}
	}
	told, node := 0, c.taskNode(r.Task)
	for _, f := range in.Findings {
		text := fmt.Sprintf("Trouvé par « %s », poids %d : %s\n%s", r.Skill, f.Weight, f.Title, f.Text)
		if f.Ref != "" && c.arrived(arrivalFinding, f.Ref, text) {
			continue
		}
		c.arrive(arrivalFinding, f.Ref, node, text)
		c.taskSignalled(r.Task, f.Weight)
		told++
	}
	return map[string]any{"handed": told, "already_told": len(in.Findings) - told}, nil
}

// arrived tells whether the last arrival of a kind about ref said the same.
func (c *core) arrived(kind, ref, text string) bool {
	var last string
	c.store.db.QueryRow(`SELECT text FROM arrivals WHERE kind = ? AND ref = ? ORDER BY id DESC LIMIT 1`, kind, ref).Scan(&last)
	return last == truncate(text, arrivalTextMax)
}
