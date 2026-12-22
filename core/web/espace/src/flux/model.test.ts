import { describe, expect, it } from "vitest";
import type { Attention, GraphNode, SubjectNext } from "../data/api";
import { around, moved, next, readingTime, UNDER, urgent } from "./model";

const n = (id: string, attention?: Partial<Attention>, more: Partial<GraphNode> = {}): GraphNode => ({
  id, title: id, weight: 1, status: "idle", created: "2026-12-15T08:00:00Z", updated: "2026-12-15T08:00:00Z", version: 1,
  attention: attention && { weight: 3, why: `why ${id}`, at: "2026-12-15T09:00:00Z", ...attention }, ...more,
});
const graph = (...xs: GraphNode[]) => Object.fromEntries(xs.map((x) => [x.id, x]));
const ids = (xs: GraphNode[]) => xs.map((x) => x.id);

const sub = (id: number, more: Partial<SubjectNext> = {}): SubjectNext => ({ id, title: `s${id}`, weight: 3, ready: true, ...more });

describe("the subjects", () => {
  it("brings the first one not put off, once its scene is there", () => {
    expect(next(null)).toBeUndefined();
    expect(next({ next: [] })).toBeUndefined();
    expect(next({ next: [sub(1, { later: "2026-12-15T12:00:00Z" }), sub(2)] })?.id).toBe(2);
    expect(next({ next: [sub(1, { ready: false }), sub(2)] })).toBeUndefined(); // its turn, not the second's
  });

  it("lets only what is urgent speak, unless put off", () => {
    expect(urgent({ next: [sub(1, { weight: 4 })] })).toBeUndefined();
    expect(urgent({ next: [sub(1), sub(2, { weight: 5 })] })?.id).toBe(2);
    expect(urgent({ next: [sub(2, { weight: 5, later: "2026-12-15T12:00:00Z" })] })).toBeUndefined();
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
    n("done", undefined, { updated: at(12), done: at(12) }),
    n("works", undefined, { updated: at(13), status: "running" }), n("pdf", undefined, { updated: at(13), file: "pdf" }),
  );
  expect(ids(moved(g, at(10), 5))).toEqual(["done", "wrote"]);
});
