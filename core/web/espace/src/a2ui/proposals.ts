import { createContext, useContext, useEffect, useState } from "react";
import { answerProposal, proposal, type Answer, type Moved, type ProposalView } from "../data/api";
import { store } from "../data/store";

// Where the Proposal and Agenda components read proposals, send an answer and
// learn that one moved (made or decided anywhere: its card, a channel, a
// plain "oui", another page): eriphe-core by default (data/api.ts: the
// proposal's card answered, the stream's "proposals" events in the store);
// the sample and the tests give their own.
export type Proposals = {
  read(ref: string): Promise<ProposalView | null>;
  answer(a: Answer): Promise<boolean>;
  // follow calls back when proposals moved; it gives a function to stop.
  follow(on: (m: Moved) => void): () => void;
};

export function followProposals(on: (m: Moved) => void): () => void {
  return store.subscribe((s, before) => {
    if (s.moved.n !== before.moved.n) on(s.moved);
  });
}

export const coreProposals: Proposals = { read: proposal, answer: answerProposal, follow: followProposals };

export const ProposalsContext = createContext<Proposals>(coreProposals);
export const useProposals = () => useContext(ProposalsContext);

// HomeNode is the node whose page shows the cards (page/Cards.tsx): a card
// of that node needs not say where it comes from. Code's, never a block's.
export const HomeNode = createContext<string | undefined>(undefined);

// useMoved is a count that grows each time one of these proposals moved
// (any, when refs is null): a component reads again when it changes.
export function useMoved(src: Proposals, refs: string[] | null): number {
  const [n, setN] = useState(0);
  const key = refs?.join(" ") ?? null;
  useEffect(() => {
    const mine = key === null ? null : new Set(key.split(" "));
    return src.follow((m) => {
      if (m.all || mine === null || m.refs.some((r) => mine.has(r))) setN((x) => x + 1);
    });
  }, [src, key]);
  return n;
}

// yesWord is what a card's Oui says, its calls unticked (left, by id)
// aside: for a card of several calls that do the same thing, what it does
// to the items of the calls ticked, counted by item (acts[n - 1] for n
// items, as eriphe-core says them: call_fold.go), never by call; else its
// verb. Its sentence and its Oui so count the same thing.
export function yesWord(p: ProposalView, left?: ReadonlySet<number>): string {
  const choices = p.choices ?? [];
  if (p.state !== "pending" || choices.length < 2 || !p.acts?.length) return p.verb;
  const n = choices.filter((c) => !left?.has(c.id)).reduce((k, c) => k + c.n, 0);
  return n > 0 ? p.acts[Math.min(n, p.acts.length) - 1] : p.verb;
}

// answerOne answers a card in one gesture (a card: link's Oui in a
// sentence, a do: line's): Oui names every call the card shows, so that
// a call folded in since waits on; then it is read again. where names the
// surface and component it is answered from, and the row (at) when bound
// inside a list.
export async function answerOne(src: Proposals, ref: string, p: ProposalView, yes: boolean, where: { surfaceId: string; componentId: string; at?: string }): Promise<{ ok: boolean; again: ProposalView | null }> {
  const choices = p.choices ?? [];
  const only = yes && choices.length > 0 ? { only: choices.map((c) => c.id), left: [] as number[] } : {};
  const ok = await src.answer({ surfaceId: where.surfaceId, componentId: where.componentId, ref: p.ref, yes, ...(where.at ? { at: where.at } : {}), ...only }).catch(() => false);
  const again = await src.read(ref).catch(() => null);
  return { ok, again };
}

export type { Answer, Moved, ProposalView };
