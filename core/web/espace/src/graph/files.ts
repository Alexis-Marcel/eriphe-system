import type { GraphNode } from "../data/api";

// The nodes that carry a file (#831): many (the attachments, the
// invoices, the photos), they must not crowd the graph. They are nodes
// like the others, but discreet: small, pale, an icon of what their file
// is (FileGlyph.tsx), their links dashed and faint; hidden unless the user
// shows them (the settings' switch, kept with the view: store.ts, files).
// Hidden, they are still found by the search and seen in the notes that
// cite them; one the user opens (from a note's link) is on the graph while
// its page is open.

// FILE_R is a file node's radius, whatever its weight or its life: always
// small, always asleep (pale, its links faint).
export const FILE_R = 7;

// shownNodes are the nodes the graph draws: all of them when the files are
// shown, else the notes and the files open; the same object when nothing
// is left out.
export function shownNodes(nodes: Record<string, GraphNode>, files: boolean, open: readonly string[]): Record<string, GraphNode> {
  if (files) return nodes;
  let out: Record<string, GraphNode> | null = null;
  for (const id in nodes) {
    if (!nodes[id].file || open.includes(id)) continue;
    out ??= { ...nodes };
    delete out[id];
  }
  return out ?? nodes;
}
