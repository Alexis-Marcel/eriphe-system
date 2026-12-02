import { useEffect, useState } from "react";
import { useWords } from "../i18n";
import { Icon as IconView } from "./icons";
import { answerOne, useMoved, useProposals, yesWord, type ProposalView } from "./proposals";

// A card answered in one gesture, inline: a card: link in a sentence
// (page/items.tsx), a do: line's yes (page/acts.tsx). One Oui, a discreet
// Non on hover, what the Oui does in code's words in its tooltip (the
// card's sentence and where it acts: « Mettre 2 mails à la corbeille ·
// compte perso »). Its Oui says what it does to as many items as the card
// acts on, never how many calls (yesWord). Decided, a short word of where
// it stands. Never on a page's row: code places no card there. The page
// draws it from what eriphe-core told (its card's ref, code's), never
// from the page's words.

// inlineTitle is what an inline Oui says on hover: the card's sentence,
// and where it acts.
export function inlineTitle(p: ProposalView): string {
  return p.context ? `${p.text} · ${p.context}` : p.text;
}

// InlineYes draws a card on a line. where: the surface and component it
// is answered from; marked: the line it sits on already carries the sign
// of someone else's words (an invitation), which it does not repeat.
export function InlineYes({ refText, where, say, marked }: { refText: string; where: { surfaceId: string; componentId: string; at?: string }; say?: boolean; marked?: boolean }) {
  const { t } = useWords();
  const src = useProposals();
  const [p, setP] = useProposal(refText);
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  if (!refText || !p) return null;
  const answer = async (yes: boolean) => {
    if (busy) return;
    setBusy(true);
    setFailed(false);
    const { ok, again } = await answerOne(src, refText, p, yes, where);
    if (!ok) setFailed(true);
    setP(again ?? p);
    setBusy(false);
  };
  if (p.state !== "pending") return <InlineState p={p} />;
  const yes = yesWord(p);
  const title = inlineTitle(p);
  return (
    <span className="a2-inline" aria-label={title} data-card={refText}>
      {p.tainted && !marked && (
        <span className="a2-inline-ext" title={t("espace.a2.proposal.tainted")}>
          <IconView name="warning" />
          <span className="sr-only">{t("espace.a2.proposal.tainted")}</span>
        </span>
      )}
      {say && p.text !== yes && <span className="a2-inline-what">{p.text}</span>}
      <button type="button" className="a2-inline-no" disabled={busy} title={t("espace.row.no")} aria-label={t("espace.row.no")} onClick={() => answer(false)}>
        <IconView name="close" />
      </button>
      <button type="button" className={`btn a2-button a2-button-primary a2-inline-yes${busy ? " is-busy" : ""}`} disabled={busy} title={title} aria-busy={busy} onClick={() => answer(true)}>
        {yes}
      </button>
      {failed && (
        <span className="a2-proposal-failed" role="alert">
          {t("espace.a2.proposal.failed")}
        </span>
      )}
    </span>
  );
}

// InlineState is a decided card's short word on its line.
function InlineState({ p }: { p: ProposalView }) {
  const { t } = useWords();
  const word = p.state === "approved" ? (p.exec === "running" ? "espace.row.running" : p.exec === "failed" ? "espace.row.failed" : "espace.row.done") : "espace.row.rejected";
  return (
    <span className={`a2-inline-state a2-inline-${p.state}${p.exec ? " a2-inline-" + p.exec : ""}`} role="status">
      <IconView name={p.state === "approved" && p.exec !== "failed" ? (p.exec === "running" ? "clock" : "check") : "close"} />
      {t(word)}
    </span>
  );
}

// useProposal is a card's proposal, read and read again each time it
// moves; undefined while it is read, null when there is none.
function useProposal(refText: string): [ProposalView | null | undefined, (p: ProposalView | null) => void] {
  const src = useProposals();
  const [p, setP] = useState<ProposalView | null | undefined>(undefined);
  useEffect(() => {
    if (!refText) return;
    let live = true;
    src.read(refText).then(
      (v) => live && setP(v),
      () => live && setP(null),
    );
    return () => {
      live = false;
    };
  }, [src, refText]);
  const moved = useMoved(src, refText ? [refText] : []);
  useEffect(() => {
    if (!moved || !refText) return;
    let live = true;
    src.read(refText).then((v) => live && setP(v), () => {});
    return () => {
      live = false;
    };
  }, [src, refText, moved]);
  return [p, setP];
}
