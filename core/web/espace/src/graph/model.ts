import type { GraphNode } from "../data/api";
import { depthOf } from "../data/store";
import { FILE_R } from "./files";

// What a node looks like on the graph comes from what it is, never chosen
// by a model: its weight, computed once by eriphe-core from its links, its
// status and its freshness (node_weight.go), sizes and lights its bubble;
// a subject is bigger than its bubbles.

// A node that carries a file is always small (files.ts).
export function radiusOf(x: GraphNode, nodes: Record<string, GraphNode>): number {
  if (x.file) return FILE_R;
  return depthOf(nodes, x.id) === 0 ? 20 + 18 * x.weight : 9 + 13 * x.weight;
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
