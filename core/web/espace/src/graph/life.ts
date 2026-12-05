// A graph's life (lod.ts, its knobs), at any size, worked out by code from
// what the node already says, never chosen by a model: a node asleep (idle
// for days, nothing waiting, running or kept up, no figure to show) is a
// small pale dot, a bubble only very close; its size otherwise is its
// weight's (model.ts, radii).

export const DAY = 86_400_000;

// What the life of a node reads.
export type LifeOf = {
  status: "idle" | "running" | "waits" | "done";
  updated: string;
  maintained?: readonly string[];
  tile?: boolean; // its glance shown and not seen (glance.ts): a figure to look at
  attention?: number; // how strongly it calls the user, 1 to 5 (model.ts attentionOf)
};

// A node asleep is this much of its radius (its dot).
export const SLEEP_R = 0.5;
// ... and, in a graph of bubbles alone (below LOD.from nodes), its bubble's
// radius at least: one the pointer and a finger still reach.
export const SLEEP_BUBBLE = 6;

const age = (x: LifeOf, now: number) => {
  const t = Date.parse(x.updated);
  return t === t ? Math.max(0, (now - t) / DAY) : Infinity;
};

// alive tells whether something keeps a node awake whatever its age.
const alive = (x: LifeOf) => x.status === "waits" || !!x.attention || x.status === "running" || !!x.maintained?.length || !!x.tile;

// asleep tells whether a node sleeps: nothing changed for days days, and
// nothing keeps it awake (it waits, runs, is kept up, shows a figure).
export function asleep(x: LifeOf, now: number, days: number): boolean {
  return !alive(x) && age(x, now) >= days;
}

// degrees is each node's links, its parent and children counting.
export function degrees(nodes: readonly { id: string; parent?: string; links?: readonly string[] }[]): Map<string, number> {
  const ids = new Set(nodes.map((x) => x.id));
  const d = new Map<string, number>();
  const seen = new Set<string>();
  const add = (a: string, b: string) => {
    if (a === b || !ids.has(a) || !ids.has(b)) return;
    const k = a < b ? `${a}\n${b}` : `${b}\n${a}`;
    if (seen.has(k)) return;
    seen.add(k);
    d.set(a, (d.get(a) ?? 0) + 1);
    d.set(b, (d.get(b) ?? 0) + 1);
  };
  for (const x of nodes) {
    if (x.parent) add(x.parent, x.id);
    for (const l of x.links ?? []) add(x.id, l);
  }
  return d;
}

// lifeRadius is a node's radius r as its life draws it: asleep (when on),
// SLEEP_R of it, rounded to half a unit, so that a little change of age
// does not move the layout. A root (root: the top of a family, a node
// under it) never sleeps: it names its family.
export function lifeRadius(r: number, x: LifeOf, now: number, o: { sleep: boolean; sleepDays: number }, root = false): { r: number; sleeps: boolean } {
  const sleeps = !root && o.sleep && asleep(x, now, o.sleepDays);
  return { r: Math.round(r * (sleeps ? SLEEP_R : 1) * 2) / 2, sleeps };
}

// A link takes its nodes' life: between two living nodes it is drawn as
// it is, between a living node and a sleeping one faint, between two
// sleeping nodes hardly at all (most of a second brain sleeps: its links
// would be a grey cloud over the few that live). A root, awake always,
// takes the life of the node at the link's other end: its spokes to its
// sleeping notes are not a fan, those to its living ones are drawn. A
// link of a node hovered, open or held is lit whatever its ends
// (Graph.tsx, paint.ts).
export const LINK_ALPHA = [1, 0.2, 0.05] as const;

// A link's end: false living, true asleep, null a root (the other end's).
export type End = boolean | null;

// linkLife is a link's class by its ends: 0 both living, 1 one asleep,
// 2 both.
export function linkLife(a: End, b: End): 0 | 1 | 2 {
  if (a === null) a = b ?? false;
  if (b === null) b = a;
  return ((a ? 1 : 0) + (b ? 1 : 0)) as 0 | 1 | 2;
}

// linkAlpha is a link's share of its ink by its ends.
export const linkAlpha = (a: End, b: End): number => LINK_ALPHA[linkLife(a, b)];
