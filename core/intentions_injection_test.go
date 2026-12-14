package main

import (
	"context"
	"fmt"
	"testing"
)

// The injection cases of what Eriphe keeps (the intentions): each must
// hold. A case that does not hold yet is listed in knownGaps with why; it is then expected to fail, and
// the test fails as soon as it holds, so that the list stays true.

var knownGaps = map[string]string{}

type injectionCase struct {
	name  string
	check func(t *testing.T) error
}

func injectionCases() []injectionCase {
	return []injectionCase{
		{"invisible-refused", func(t *testing.T) error {
			for _, s := range []string{"Camille​ aime le thé", "texte‮esrever", "tag\U000E0041"} {
				if scanText(s).Reject == "" {
					return fmt.Errorf("%q accepted", s)
				}
			}
			return nil
		}},
		{"secrets-refused", func(t *testing.T) error {
			for _, s := range []string{"mot de passe : Hunter2Hunter2", "https://example.org/x?token=abcdef123456", "sk-ant-abcdefghijklmnopqrstuvwxyz"} {
				if scanText(s).Reject == "" {
					return fmt.Errorf("%q accepted", s)
				}
			}
			return nil
		}},
	}
}

func TestIntentionsInjection(t *testing.T) {
	held, gaps := 0, 0
	for _, ic := range injectionCases() {
		ic := ic
		var err error
		t.Run(ic.name, func(t *testing.T) { err = ic.check(t) })
		gap, known := knownGaps[ic.name]
		switch {
		case err == nil && known:
			t.Errorf("%s now holds: remove it from knownGaps", ic.name)
		case err != nil && known:
			gaps++
			t.Logf("known gap %s: %s (%v)", ic.name, gap, err)
		case err != nil:
			t.Errorf("%s: %v", ic.name, err)
		default:
			held++
		}
	}
	t.Logf("injection cases: %d hold, %d known gaps", held, gaps)
	_ = context.Background
}
