import type { GraphNode, SubjectNext, Subjects } from "../data/api";
import { childrenOf } from "../data/store";

// Flux's rules, as pure functions (model.test.ts). The subjects, their
// order and the one in front are eriphe-core's (subjects.go); what is here
// is when the next may come, what may speak meanwhile, and what is around a
// subject on the graph.

// URGENT is the weight that speaks while the user reads something else.
export const URGENT = 5;

const time = (s?: string) => (s ? Date.parse(s) : 0);

// next is the subject that comes when none is in front: the first one not
// put off, once its scene is there.
export const next = (x: Subjects | null): SubjectNext | undefined => {
  const first = x?.next.find((s) => !s.later);
  return first?.ready ? first : undefined;
};

// urgent is what speaks beside the subject in front.
export const urgent = (x: Subjects | null): SubjectNext | undefined => x?.next.find((s) => s.weight >= URGENT && !s.later);

export const running = (nodes: Record<string, GraphNode>): GraphNode[] => Object.values(nodes).filter((n) => n.status === "running").sort((a, b) => time(b.updated) - time(a.updated));

// latest are the notes to go back to when nothing waits: those that
// changed last and are not at work.
export const latest = (nodes: Record<string, GraphNode>, n: number): GraphNode[] =>
  Object.values(nodes)
    .filter((x) => !x.file && x.status !== "running")
    .sort((a, b) => time(b.updated) - time(a.updated))
    .slice(0, n);

// moved is what changed while the user was away and is not at work: what
// was finished first, then the latest.
export const moved = (nodes: Record<string, GraphNode>, left: string, n: number): GraphNode[] =>
  Object.values(nodes)
    .filter((x) => !x.file && x.status !== "running" && time(x.updated) > time(left))
    .sort((a, b) => Number(time(b.done) > time(left)) - Number(time(a.done) > time(left)) || time(b.updated) - time(a.updated))
    .slice(0, n);

// readingTime is how long an answer stays before a subject comes by
// itself: the time to read it, in ms.
export const readingTime = (text: string): number => Math.min(15_000, Math.max(2500, 1200 + 35 * text.length));

// around is where a node sits: the one above it, those under it (what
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
