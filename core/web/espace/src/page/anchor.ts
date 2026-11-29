import { createStore, useStore } from "zustand";

// Where a link asked a page to open ([[Title#page=7]], [[Title#t=0:14]]):
// the anchor written after its #, by node, with a count so that the same
// link followed again goes there again. The page of a file goes there
// (FileView: a PDF's page, a recording's time); nothing else reads it,
// and the view eriphe-core keeps does not hold it.
export type Anchor = { at: string; n: number };

const anchors = createStore<Record<string, Anchor | undefined>>(() => ({}));
let count = 0;

// openAt says node id's page is to open at anchor at.
export function openAt(id: string, at: string) {
  anchors.setState({ [id]: { at: at.trim(), n: ++count } });
}

// arrived says node id's page went where it was asked (the n-th time),
// or closed: opened again later, it opens at its start.
export function arrived(id: string, n?: number) {
  const a = anchors.getState()[id];
  if (a && (n === undefined || a.n === n)) anchors.setState({ [id]: undefined });
}

// useAnchor is where node id's page was last asked to open.
export const useAnchor = (id: string) => useStore(anchors, (s) => s[id]);

// pdfPage is the page an anchor names (page=7), 0 for none.
export function pdfPage(a?: Anchor): number {
  const m = /^page=(\d+)$/i.exec(a?.at ?? "");
  return m ? Number(m[1]) : 0;
}

// mediaTime is the time an anchor names (t=0:14, t=1:02:03, t=14), in
// seconds; 0 for none.
export function mediaTime(a?: Anchor): number {
  const m = /^t=(?:(\d+):)?(?:(\d+):)?(\d+(?:\.\d+)?)$/i.exec(a?.at ?? "");
  if (!m) return 0;
  const parts = [m[1], m[2], m[3]].filter((x) => x !== undefined).map(Number);
  return parts.reduce((s, x) => s * 60 + x, 0);
}
