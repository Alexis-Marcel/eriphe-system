import type { GraphNode } from "../data/api";
import { childrenOf } from "../data/store";

// Flux's rules, as pure functions (model.test.ts): what comes to the user
// and in which order, what may interrupt what they read, and what is
// around a subject. Everything is read from the graph's rows as
// eriphe-core streams them; nothing here decides what matters: the weights
// are the attention queue's (attention.go), by Eriphe and the user's rules.

// BROUGHT is the weight from which a node comes in front by itself; a
// lighter one is a glance: the overview lists it. What waits for a yes
// always comes.
export const BROUGHT = 3;
// CUTS is the weight that may speak while the user reads something else,
// when it weighs more than what they read.
export const CUTS = 4;

const time = (s?: string) => (s ? Date.parse(s) : 0);

// queue is what comes in front, in order: what was put off after the rest,
// the heaviest first, then who has waited the longest.
export function queue(nodes: Record<string, GraphNode>): GraphNode[] {
  return Object.values(nodes)
    .filter((n) => n.attention && (n.attention.weight >= BROUGHT || n.attention.act))
    .sort((a, b) => {
      const x = a.attention!, y = b.attention!;
      return time(x.later) - time(y.later) || y.weight - x.weight || time(x.at) - time(y.at) || (a.id < b.id ? -1 : 1);
    });
}

// glances are what is there to see, and asks nothing: the light items, and
// the results of a work finished, which stay until the user says it done
// (node_status.go: waits, with no item).
export function glances(nodes: Record<string, GraphNode>): GraphNode[] {
  return Object.values(nodes)
    .filter((n) => (n.attention ? n.attention.weight < BROUGHT && !n.attention.act : n.status === "waits"))
    .sort((a, b) => time(b.attention?.at ?? b.updated) - time(a.attention?.at ?? a.updated));
}

export const running = (nodes: Record<string, GraphNode>): GraphNode[] => Object.values(nodes).filter((n) => n.status === "running").sort((a, b) => time(b.updated) - time(a.updated));

// latest are the subjects to go back to when nothing waits: the notes that
// changed last, neither at work nor waiting.
export const latest = (nodes: Record<string, GraphNode>, n: number): GraphNode[] =>
  Object.values(nodes)
    .filter((x) => !x.file && !x.attention && x.status !== "running" && x.status !== "waits")
    .sort((a, b) => time(b.updated) - time(a.updated))
    .slice(0, n);

// moved is what changed while the user was away, and neither waits for them
// nor is at work: what was finished first, then the latest.
export const moved = (nodes: Record<string, GraphNode>, left: string, n: number): GraphNode[] =>
  Object.values(nodes)
    .filter((x) => !x.file && !x.attention && x.status !== "running" && time(x.updated) > time(left))
    .sort((a, b) => Number(time(b.done) > time(left)) - Number(time(a.done) > time(left)) || time(b.updated) - time(a.updated))
    .slice(0, n);

// readingTime is how long an answer stays in front before the screen goes on:
// the time to read it, in ms.
export const readingTime = (text: string): number => Math.min(15_000, Math.max(2500, 1200 + 35 * text.length));

// next is what comes after the subject the user leaves.
export const next = (nodes: Record<string, GraphNode>, leaving: string | null): GraphNode | undefined => queue(nodes).find((n) => n.id !== leaving);

// cuts is what may speak while the user reads front: what waits, not put
// off, heavy enough and heavier than what they read, and that they did not
// have in front already (met, by itemKey); undefined: nothing.
export function cuts(nodes: Record<string, GraphNode>, front: string, met: ReadonlySet<string> = new Set()): GraphNode | undefined {
  const here = nodes[front]?.attention?.weight ?? 0;
  return queue(nodes).find((n) => n.id !== front && !n.attention!.later && n.attention!.weight >= CUTS && n.attention!.weight > here && !met.has(itemKey(n)));
}

// itemKey tells an item from the one that comes later on the same node.
export const itemKey = (n: GraphNode) => `${n.id}@${n.attention?.at}@${n.attention?.weight}`;

// around is where a subject sits: the one above it, those under it (what
// waits or runs first, then the latest), those it is linked to either way;
// a few of each, and how many more.
export const UNDER = 5;
export const LINKED = 4;
export type Around = { up?: GraphNode; under: GraphNode[]; moreUnder: number; linked: GraphNode[]; moreLinked: number };

export function around(nodes: Record<string, GraphNode>, id: string): Around {
  const me = nodes[id];
  if (!me) return { under: [], moreUnder: 0, linked: [], moreLinked: 0 };
  const rank = (n: GraphNode) => (n.attention || n.status === "waits" ? 0 : n.status === "running" ? 1 : 2);
  const sort = (xs: GraphNode[]) => xs.filter((n) => n && !n.file).sort((a, b) => rank(a) - rank(b) || time(b.updated) - time(a.updated));
  const under = sort((childrenOf(nodes).get(id) ?? []).map((k) => nodes[k]));
  const near = new Set([id, me.parent, ...under.map((n) => n.id)]);
  const ids = new Set([...(me.links ?? []), ...Object.values(nodes).filter((n) => n.links?.includes(id)).map((n) => n.id)]);
  const linked = sort([...ids].filter((k) => !near.has(k)).map((k) => nodes[k]));
  return {
    up: me.parent ? nodes[me.parent] : undefined,
    under: under.slice(0, UNDER),
    moreUnder: Math.max(0, under.length - UNDER),
    linked: linked.slice(0, LINKED),
    moreLinked: Math.max(0, linked.length - LINKED),
  };
}
