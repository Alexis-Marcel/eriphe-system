import { describe, expect, it } from "vitest";
import type { Attention, GraphNode } from "../data/api";
import { around, cuts, glances, itemKey, moved, next, queue, readingTime, UNDER } from "./model";

const n = (id: string, attention?: Partial<Attention>, more: Partial<GraphNode> = {}): GraphNode => ({
  id, title: id, weight: 1, status: "idle", created: "2026-12-15T08:00:00Z", updated: "2026-12-15T08:00:00Z", version: 1,
  attention: attention && { weight: 3, why: `why ${id}`, at: "2026-12-15T09:00:00Z", ...attention }, ...more,
});
const graph = (...xs: GraphNode[]) => Object.fromEntries(xs.map((x) => [x.id, x]));
const ids = (xs: GraphNode[]) => xs.map((x) => x.id);

describe("the queue", () => {
  it("brings the heaviest first, then who waited the longest, then what was put off", () => {
    const g = graph(
      n("late", { at: "2026-12-15T10:00:00Z" }),
      n("early", { at: "2026-12-15T08:30:00Z" }),
      n("heavy", { weight: 4, at: "2026-12-15T11:00:00Z" }),
      n("off2", { weight: 5, later: "2026-12-15T12:10:00Z" }),
      n("off1", { later: "2026-12-15T12:00:00Z" }),
      n("quiet", {}),
      n("plain", undefined),
    );
    expect(ids(queue(g))).toEqual(["heavy", "early", "quiet", "late", "off1", "off2"]);
    expect(next(g, "heavy")?.id).toBe("early");
    expect(next(graph(n("only", {})), "only")).toBeUndefined();
  });

  it("leaves what is only a glance to the overview, but never a yes to give", () => {
    const g = graph(n("glance", { weight: 2 }), n("result", undefined, { status: "waits" }), n("rule", { weight: 1, act: true }));
    expect(ids(queue(g))).toEqual(["rule"]);
    expect(ids(glances(g))).toEqual(["glance", "result"]);
  });

  it("lets only what is heavy, and heavier than what is read, speak", () => {
    const g = graph(n("read", { weight: 4 }), n("same", { weight: 4 }), n("light", {}));
    expect(cuts(g, "read")).toBeUndefined();
    g.fire = n("fire", { weight: 5 });
    expect(cuts(g, "read")?.id).toBe("fire");
    g.fire.attention!.later = "2026-12-15T12:00:00Z";
    expect(cuts(g, "read")).toBeUndefined();
    expect(cuts(g, "light")?.id).toBe("read");
  });

  it("never announces what the user already had in front, but says what is new on it", () => {
    const g = graph(n("front", {}), n("quote", { weight: 4 }));
    const met = new Set([itemKey(g.quote)]);
    expect(cuts(g, "front")?.id).toBe("quote");
    expect(cuts(g, "front", met)).toBeUndefined();
    expect(cuts({ ...g, quote: n("quote", { weight: 4, at: "2026-12-15T13:00:00Z" }) }, "front", met)?.id).toBe("quote");
  });
});

describe("what comes", () => {
  it("leaves the time to read an answer, within bounds", () => {
    expect(readingTime("C'est lancé.")).toBe(2500);
    expect(readingTime("x".repeat(200))).toBe(8200);
    expect(readingTime("x".repeat(5000))).toBe(15_000);
  });
});

describe("around a subject", () => {
  it("is what it belongs to, what is under it, and its links either way, each once", () => {
    const g = graph(
      n("up"), n("me", undefined, { parent: "up", links: ["out", "kid", "pdf", "gone"] }),
      n("kid", undefined, { parent: "me" }), n("waits", {}, { parent: "me" }),
      n("pdf", undefined, { parent: "me", file: "pdf" }),
      n("out"), n("in", undefined, { links: ["me"] }), n("far"),
    );
    const a = around(g, "me");
    expect(a.up?.id).toBe("up");
    expect(ids(a.under)).toEqual(["waits", "kid"]);
    expect(ids(a.linked).sort()).toEqual(["in", "out"]);
  });

  it("shows a few and counts the rest", () => {
    const g = graph(n("me"), ...Array.from({ length: UNDER + 3 }, (_, i) => n(`k${i}`, undefined, { parent: "me" })));
    const a = around(g, "me");
    expect([a.under.length, a.moreUnder]).toEqual([UNDER, 3]);
  });
});

it("tells what moved while the user was away, the finished first", () => {
  const at = (h: number) => `2026-12-15T${String(h).padStart(2, "0")}:00:00Z`;
  const g = graph(
    n("before", undefined, { updated: at(9) }), n("wrote", undefined, { updated: at(13) }),
    n("done", undefined, { updated: at(12), done: at(12) }), n("waits", {}, { updated: at(13) }),
    n("works", undefined, { updated: at(13), status: "running" }), n("pdf", undefined, { updated: at(13), file: "pdf" }),
  );
  expect(ids(moved(g, at(10), 5))).toEqual(["done", "wrote"]);
});
