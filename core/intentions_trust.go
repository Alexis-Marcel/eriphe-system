package main

import (
	"fmt"
	"regexp"
	"strings"
)

// Who may write an intention is decided here, in code: a prompt injection
// read in a mail or a page must not become something Eriphe owes or
// reminds. The rules:
//
//   - every write goes through the scanner (scan.go): instructions to the
//     model, invisible characters, secrets and tokenised links are
//     refused, softer imperative wording is flagged and only proposed.

// rememberRequest: wording of mine that asks Eriphe to keep something.
var rememberRequest = regexp.MustCompile(`(?i)\b(retiens|retenir|souviens|souvenir|rappelle[- ]toi|mémorise|memorise|mémoriser|note (que|bien|ça|ca)|garde en (tête|tete|mémoire|memoire)|n'oublie pas|oublie pas|remember|keep in mind|note that|don't forget|do not forget|mets? (le |la |ça |ca )?(dans|en) (ta )?mémoire|enregistre|ajoute à ta mémoire|à l'avenir|a l'avenir|la prochaine fois|désormais|dorénavant|corrige|mets à jour|oublie|forget)\b`)

// How a brain write is recorded (writeDecision.Status).
const (
	writeActive   = "active"
	writeProposed = "proposed" // waits for my approval
)

// writeDecision is how a brain write is recorded, or why it is refused.
type writeDecision struct {
	Status string // writeActive, or writeProposed
	Trust  string
	Source string // source_kind
	Ref    string
	Why    string // why it is only proposed
}

// decideBrainWrite applies the rules to a brain's intention: ref cites
// my message (msg:N) when it comes from my words.
func (c *core) decideBrainWrite(ref string, scan scanResult) (writeDecision, error) {
	d := writeDecision{Status: writeActive, Trust: trustFirstParty, Source: srcBrain, Ref: strings.TrimSpace(ref)}
	if scan.Reject != "" {
		return d, fmt.Errorf("refused: %s", scan.Reject)
	}
	msg, owner := c.ownerMessage(d.Ref)
	if owner {
		d.Trust = trustOwner
		d.Ref = fmt.Sprintf("msg:%d", msg.Seq)
	}
	if ch := c.turnGuest(); ch != "" && !owner {
		d.Status, d.Why = writeProposed, "the message came through "+ch+", a channel the user did not trust"
	}
	if containsStr(scan.Flags, "imperative") && !owner {
		d.Status = writeProposed
		d.Why = "it reads like an instruction, and does not come from the user's own message"
	}
	return d, nil
}
