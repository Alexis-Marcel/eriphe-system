import { describe, expect, it } from "vitest";
import { FILE_R } from "./files";
import { degrees } from "./life";
import { radii, SIZE } from "./model";

type N = { id: string; parent?: string; links?: string[]; file?: "pdf" };
const sizes = (list: N[]) => radii(list, degrees(list.filter((x) => !x.file)));

// A node's size is its weight on the graph, never one a model chose: its
// links, plus its children's weights, plus a domain's start for a node
// without a parent; by the logarithm of the weight.
describe("a node's size", () => {
  it("adds up the tree: a parent is bigger than any of its children, and so up to the root", () => {
    const r = sizes([{ id: "p" }, { id: "a", parent: "p" }, { id: "b", parent: "a" }, { id: "c", parent: "a" }, { id: "d", parent: "a", links: ["x"] }, { id: "x" }]);
    expect(r.get("a")!).toBeGreaterThan(Math.max(r.get("b")!, r.get("c")!, r.get("d")!));
    expect(r.get("p")!).toBeGreaterThan(r.get("a")!);
    // a link counts at both ends, never adding up along it
    expect(r.get("d")!).toBeGreaterThan(r.get("b")!);
    expect(r.get("x")!).toBeLessThan(r.get("p")!);
  });

  it("makes a node without a parent a domain's start, bigger than a child as linked", () => {
    const r = sizes([{ id: "alone" }, { id: "p" }, { id: "c", parent: "p" }]);
    expect(r.get("alone")!).toBeGreaterThan(r.get("c")!);
    expect(r.get("alone")).toBeCloseTo(SIZE.min + SIZE.grow * Math.log1p(SIZE.root), 9);
  });

  it("grows by the logarithm: a thousand nodes under one never make it immense", () => {
    const many = (n: number) => sizes([{ id: "p" }, ...Array.from({ length: n }, (_, i) => ({ id: `c${i}`, parent: "p" }))]).get("p")!;
    expect(many(1000)).toBeLessThanOrEqual(SIZE.max);
    // ten times the weight, the same few pixels more
    expect(many(1000) - many(100)).toBeLessThanOrEqual(SIZE.grow * Math.log(10) + 1e-9);
    expect(many(10)).toBeGreaterThan(many(1));
  });

  it("keeps a node that carries a file small, counting in no one's weight", () => {
    const r = sizes([{ id: "p" }, { id: "f", parent: "p", file: "pdf" }]);
    expect(r.get("f")).toBe(FILE_R);
    expect(r.get("p")).toBe(sizes([{ id: "p" }]).get("p"));
  });
});
