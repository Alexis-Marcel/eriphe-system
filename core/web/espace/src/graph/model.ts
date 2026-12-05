import type { GraphNode } from "../data/api";
import { depthOf } from "../data/store";
import { FILE_R } from "./files";

// What a node looks like on the graph comes from what it is, never chosen
// by a model. Two sizes of bubble: a node without a parent, a domain's
// start, is always bigger than any node under one (SIZE.rootMin to max,
// against min to childMax). Within each, its size is its weight on the
// graph: its links, plus the weights of its children (they add up the
// tree, never along a link), so a parent is bigger than its children; the
// radius grows as the logarithm of the weight: ten times the weight, the
// same few pixels more, a thousand nodes under one never making it
// immense. A node that carries a file is always small (files.ts), and
// counts in no one's weight.
export const SIZE = { min: 9, childMax: 30, rootMin: 34, max: 64, grow: 4 };

// radii are the nodes' radii, by their weight; degree their links (the
// parent's and the children's counting, life.ts degrees).
export function radii(list: readonly Pick<GraphNode, "id" | "parent" | "file">[], degree: ReadonlyMap<string, number>): Map<string, number> {
  const ids = new Set(list.filter((x) => !x.file).map((x) => x.id));
  const kids = new Map<string, string[]>();
  for (const x of list) if (!x.file && x.parent && ids.has(x.parent)) kids.set(x.parent, [...(kids.get(x.parent) ?? []), x.id]);
  const parent = new Map(list.map((x) => [x.id, x.parent && ids.has(x.parent) ? x.parent : undefined]));
  const weight = new Map<string, number>();
  const of = (id: string, depth = 0): number => {
    const had = weight.get(id);
    if (had !== undefined) return had;
    let w = degree.get(id) ?? 0;
    // (a loop of parents, never in a real graph, ends the climb)
    if (depth < 64) for (const k of kids.get(id) ?? []) w += of(k, depth + 1);
    weight.set(id, w);
    return w;
  };
  const out = new Map<string, number>();
  for (const x of list) {
    const g = SIZE.grow * Math.log1p(of(x.id));
    out.set(x.id, x.file ? FILE_R : parent.get(x.id) ? Math.min(SIZE.childMax, SIZE.min + g) : Math.min(SIZE.max, SIZE.rootMin + g));
  }
  return out;
}

// depthShown is a node's depth as the graph draws it: a file node is never
// a subject, even with no parent.
export const depthShown = (nodes: Record<string, GraphNode>, x: GraphNode) => {
  const d = depthOf(nodes, x.id);
  return x.file ? Math.max(1, d) : d;
};

// waits tells whether a node calls the user: it waits for their answer
// (its status, eriphe-core's), or something waits for them on it (its
// attention, until they open it).
export const waits = (x: GraphNode) => x.status === "waits" || !!x.attention;

// attentionOf is how strongly a node calls the user, 0 to 5: its
// attention's weight; a node that waits for an answer without one, 4.
export const attentionOf = (x: Pick<GraphNode, "status" | "attention">) => x.attention?.weight ?? (x.status === "waits" ? 4 : 0);

// haloOf is a halo's strength for an attention of 0 to 5: a faint glow
// for 1, the full halo for 5.
export const haloOf = (weight: number) => (weight <= 0 ? 0 : 0.3 + (0.7 * Math.min(5, weight)) / 5);

// titleOf is a node's name as plain words (a label, a sentence): its
// title, marked with ⚠ when it may be someone else's words, never
// replaced; fallback only when it has none. On screen, NodeTitle
// (Title.tsx) draws the mark.
export const titleOf = (x: GraphNode | undefined, fallback: string) => {
  const title = x?.title || fallback;
  return x?.titleExternal ? `${title} ⚠` : title;
};

// plainTitle is a node's title alone, for what measures or shortens it.
export const plainTitle = (x: GraphNode | undefined, fallback: string) => x?.title || fallback;

// codeOf is the short word inside a subject's bubble.
export const codeOf = (title: string) => title.replace(/[^\p{L}\p{N}]/gu, "").slice(0, 3).toUpperCase() || "·";

// labelBox is the room a node's label takes under it, roughly: its title
// and, while it runs, its line.
export function labelBox(x: GraphNode, title: string, d: number, r: number) {
  const run = !!x.line && x.status === "running";
  const long = Math.max(title.length, run ? x.line!.length * 0.9 : 0);
  return { r, lw: Math.min(300, long * (d === 0 ? 8.4 : 7.4) + 8), lh: d === 0 ? 44 : run ? 34 : 18 };
}

// listOrder is the graph as the list reads it: each root, then the nodes
// under it, depth first, each group in the order it was made.
export function listOrder(nodes: Record<string, GraphNode>): GraphNode[] {
  const made = (a: GraphNode, b: GraphNode) => a.created.localeCompare(b.created) || a.id.localeCompare(b.id);
  const kids = new Map<string, GraphNode[]>();
  const roots: GraphNode[] = [];
  for (const x of Object.values(nodes)) {
    if (!x.parent || !nodes[x.parent]) roots.push(x);
    else {
      const k = kids.get(x.parent);
      if (k) k.push(x);
      else kids.set(x.parent, [x]);
    }
  }
  const out: GraphNode[] = [];
  const seen = new Set<string>();
  const walk = (x: GraphNode) => {
    if (seen.has(x.id)) return;
    seen.add(x.id);
    out.push(x);
    for (const k of (kids.get(x.id) ?? []).sort(made)) walk(k);
  };
  roots.sort(made).forEach(walk);
  return out;
}
