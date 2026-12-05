// A graph's labels, as a map names its towns: a label shows only where it
// does not overlap the label of a bigger node, the biggest placed first;
// the ones kept (the node hovered, the one held and their neighbours)
// always show, before all others.

// A label's box, under its node of radius r: left, top, right, bottom.
export type LabelBox = { id: string; r: number; l: number; t: number; rt: number; b: number };

// shownLabels are the labels that show, of those boxes.
export function shownLabels(all: readonly LabelBox[], keep: ReadonlySet<string>): Set<string> {
  const order = [...all].sort((a, c) => +keep.has(c.id) - +keep.has(a.id) || c.r - a.r || (a.id < c.id ? -1 : 1));
  const placed: LabelBox[] = [];
  const out = new Set<string>();
  for (const a of order) {
    if (!keep.has(a.id) && placed.some((o) => a.l < o.rt && o.l < a.rt && a.t < o.b && o.t < a.b)) continue;
    placed.push(a);
    out.add(a.id);
  }
  return out;
}
