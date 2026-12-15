import { describe, expect, it } from "vitest";
import type { GraphNode, OrbWords } from "./api";
import {
  applyDoc, applyMoved, applyNodes, applyNotes, applyOrb, applyProgress, applyShow, closePage, empty, NOTES_KEPT,
  landed, openPage, pathOf, restore, setClosed, setGraphCentring, setGraphFiles, setGraphForces, setSent, setTheme, SHOW_FRESH, subtree, talkTo, viewOf, type State,
} from "./store";
import { DEFAULT_FORCES, FORCE_RANGES } from "../graph/layout";

const node = (id: string, more: Partial<GraphNode> = {}): GraphNode => ({
  id, title: id.toUpperCase(), weight: 0.6, status: "idle", created: "2026-11-18T10:00:00Z", updated: "2026-11-18T10:00:00Z", version: 1, ...more,
});

function withGraph(): State {
  return applyNodes(empty(), { reset: true, nodes: [node("a"), node("a1", { parent: "a" }), node("a2", { parent: "a" }), node("b"), node("b1", { parent: "b" })] });
}

describe("the store", () => {
  it("takes the graph whole, then the rows that changed, and drops those that left", () => {
    let s = withGraph();
    expect(Object.keys(s.nodes)).toHaveLength(5);
    s = applyNodes(s, { nodes: [node("a1", { parent: "a", weight: 0.6, status: "running", line: "Trois articles lus" })] });
    expect(s.nodes.a1.line).toBe("Trois articles lus");
    s = applyNodes(s, { gone: ["b1"] });
    expect(s.nodes.b1).toBeUndefined();
    s = applyNodes(s, { reset: true, nodes: [node("c")] });
    expect(Object.keys(s.nodes)).toEqual(["c"]);
  });

  it("opens a page alone, or beside the others, and the console talks to it", () => {
    let s = withGraph();
    s = openPage(s, "a1");
    expect(s.open).toEqual(["a1"]);
    s = openPage(s, "b", true);
    expect(s.open).toEqual(["a1", "b"]);
    expect(s.talk).toBe("b");
    s = talkTo(s, "a1");
    expect(s.talk).toBe("a1");
    // closing one page closes that one only
    s = closePage(s, "b");
    expect(s.open).toEqual(["a1"]);
    expect(s.talk).toBe("a1");
    s = openPage(s, "a2");
    expect(s.open).toEqual(["a2"]);
    // closing the last one, the console talks to the home
    expect(closePage(s, "a2")).toMatchObject({ open: [], talk: null });
    // a node that is not there opens nothing
    expect(openPage(s, "zz")).toBe(s);
  });

  it("closes the page of a node that left the graph", () => {
    let s = openPage(openPage(withGraph(), "a1"), "b1", true);
    s = applyNodes(s, { gone: ["b1"] });
    expect(s.open).toEqual(["a1"]);
    expect(s.talk).toBe("a1");
  });

  it("leaves a subject without opening anything, once, when Eriphe moves on", () => {
    const now = Date.now(), at = new Date(now).toISOString();
    const s = applyShow(withGraph(), { node: "", seq: 1, at, leave: true }, now);
    expect(s.leaving).toEqual({ seq: 1, node: "" });
    expect(s.pending).toBeNull();
    expect(applyShow(s, { node: "", seq: 1, at, leave: true }, now)).toBe(s);
  });

  it("opens the page Eriphe shows, once, beside what is open, the console where it was; an old one is not news", () => {
    const now = Date.parse("2026-11-18T12:00:00Z");
    let s = openPage(withGraph(), "a");
    const old = applyShow(s, { node: "b", seq: 4, at: new Date(now - SHOW_FRESH - 1000).toISOString() }, now);
    expect(old.open).toEqual(["a"]);
    expect(old.shown).toBe(4);
    s = applyShow(s, { node: "b", seq: 4, at: new Date(now - 1000).toISOString() }, now);
    expect(s.open).toEqual(["a", "b"]);
    expect(s.talk).toBe("a");
    // from the home, the console stays the home's, whatever comes or goes
    let h = applyShow(withGraph(), { node: "b", seq: 5, at: new Date(now).toISOString() }, now);
    expect(h).toMatchObject({ open: ["b"], talk: null });
    h = applyNodes(h, { nodes: [node("c")] });
    expect(h.talk).toBeNull();
    h = applyShow(h, { node: "a", seq: 6, at: new Date(now).toISOString() }, now);
    expect(closePage(h, "b")).toMatchObject({ open: ["a"], talk: null });
    s = closePage(s, "b");
    // the same show again (the stream connected again): nothing
    expect(applyShow(s, { node: "b", seq: 4, at: new Date(now).toISOString() }, now)).toBe(s);
  });

  it("keeps the show of a node the graph does not have yet, and opens it when its row comes", () => {
    const now = Date.parse("2026-11-18T12:00:00Z");
    const at = new Date(now).toISOString();
    let s = openPage(withGraph(), "a");
    s = applyShow(s, { node: "new", seq: 7, at }, now);
    expect(s.open).toEqual(["a"]);
    expect(s.shown).toBe(7);
    s = applyNodes(s, { nodes: [node("other")] });
    expect(s.open).toEqual(["a"]);
    s = applyNodes(s, { nodes: [node("new")] });
    expect(s.open).toEqual(["a", "new"]);
    expect(s.talk).toBe("a");
    expect(s.pending).toBeNull();
    // asked from the home, it takes the bar with it when it comes
    let h = applyShow(withGraph(), { node: "subject", seq: 8, at, talk: true }, now);
    expect(h.open).toEqual([]);
    h = applyNodes(h, { nodes: [node("subject")] });
    expect(h).toMatchObject({ open: ["subject"], talk: "subject" });
    // a newer show drops the one that waited: shows open in their order
    let o = applyShow(withGraph(), { node: "late", seq: 9, at }, now);
    o = applyShow(o, { node: "b", seq: 10, at }, now);
    o = applyNodes(o, { nodes: [node("late")] });
    expect(o.open).toEqual(["b"]);
  });

  it("moves the console into a subject opened from the home, never from a page", () => {
    const now = Date.parse("2026-11-18T12:00:00Z");
    const at = new Date(now).toISOString();
    const h = applyShow(withGraph(), { node: "b", seq: 1, at, talk: true }, now);
    expect(h).toMatchObject({ open: ["b"], talk: "b" });
    const s = applyShow(openPage(withGraph(), "a"), { node: "b", seq: 1, at, talk: true }, now);
    expect(s).toMatchObject({ open: ["a", "b"], talk: "a" });
  });

  it("keeps what the orb shows, whatever page the bar talks to", () => {
    let s = openPage(withGraph(), "a");
    s = applyOrb(s, { asked: 2, answer: { seq: 3, node: "b", text: "Oui." }, cards: ["view:1", 2 as unknown as string] });
    expect(s.orb?.answer).toEqual({ seq: 3, node: "b", text: "Oui." });
    expect(s.orb?.cards).toEqual(["view:1"]);
    // words that are not words are dropped, never drawn
    s = applyOrb(s, { answer: { seq: "x", text: 1 } as unknown as OrbWords, work: { node: 3 as unknown as string } });
    expect(s.orb?.answer).toBeUndefined();
    expect(s.orb?.work).toEqual({ node: undefined, draft: undefined });
    // talking to another page keeps it
    expect(talkTo(openPage(s, "b", true), "b").orb).toBe(s.orb);
  });

  it("holds the message sent until eriphe-core has it", () => {
    let s = applyOrb(withGraph(), { asked: 5 });
    s = setSent(s, { text: "Et alors ?", after: 5, to: null });
    expect(applyOrb(s, { asked: 5 }).sent).not.toBeNull();
    expect(applyOrb(s, { asked: 5, waiting: [{ seq: 6, text: "Et alors ?" }] }).sent).toBeNull();
    expect(applyOrb(s, { asked: 6 }).sent).toBeNull();
    expect(landed(null, null)).toBe(false);
  });

  it("counts what changed: versions, traces, progress, proposals, notices", () => {
    let s = withGraph();
    s = applyDoc(applyDoc(s, { id: "a", version: 2 }), { id: "a", trace: true });
    expect(s.docs.a).toBe(1);
    expect(s.traces.a).toBe(1);
    s = applyProgress(s, { node: "a1", text: "1/2", at: "2026-11-18T10:00:00Z" });
    expect(s.progress.a1.text).toBe("1/2");
    s = applyMoved(s, { refs: ["card:1"], nodes: ["a", 3 as never] });
    expect(s.moved).toMatchObject({ n: 1, refs: ["card:1"], nodes: ["a"] });
    expect(applyMoved(s, { refs: [] })).toBe(s);
    for (let i = 0; i < NOTES_KEPT + 2; i++) s = applyNotes(s, [{ id: i, body: { fr: "x" }, url: "/" }]);
    expect(s.notes.map((n) => n.id)).toEqual([2, 3, 4, 5]);
  });

  it("reads the graph's parents", () => {
    const s = withGraph();
    expect(pathOf(s.nodes, "a2")).toEqual(["a", "a2"]);
    expect(subtree(s.nodes, "a").sort()).toEqual(["a", "a1", "a2"]);
  });

  it("comes back as the user left it: its pages once their nodes come, the theme", () => {
    const orb = { answer: 41, seen: 12, failed: 0 };
    let s = restore(empty(), { open: ["a1", "gone", "b"], talk: "a1", shown: 4, theme: "dark", orb });
    expect(s).toMatchObject({ open: ["a1", "gone", "b"], talk: "a1", shown: 4, theme: "dark", closed: orb });
    s = applyNodes(s, { reset: true, nodes: [node("a"), node("a1", { parent: "a" }), node("b")] });
    expect(s.open).toEqual(["a1", "b"]);
    expect(s.talk).toBe("a1");
    expect(viewOf(s)).toEqual({ open: ["a1", "b"], talk: "a1", shown: 4, theme: "dark", orb });
    // What the user closed of the orb's: a closed one again changes nothing.
    expect(setClosed(s, s.closed)).toBe(s);
    expect(restore(empty(), { open: [], orb: { answer: -1, seen: "x" } as never }).closed).toEqual({ answer: 0, seen: 0, failed: 0 });
    // A show the user already took, given again as the stream opens, opens nothing.
    expect(applyShow(s, { node: "a", seq: 4, at: new Date().toISOString() }).open).toEqual(["a1", "b"]);
    // What eriphe-core kept that is not a view reads as nothing.
    expect(restore(empty(), { open: [3 as unknown as string], talk: "x", theme: "pink" as never })).toMatchObject({ open: [], talk: null, theme: "" });
    expect(restore(empty(), { open: ["a"] }).talk).toBeNull();
  });

  it("keeps the theme chosen", () => {
    const s = empty();
    const t = setTheme(s, "light");
    expect(t.theme).toBe("light");
    expect(setTheme(t, "light")).toBe(t);
  });

  it("keeps the graph's forces and its centring, only what differs from the defaults", () => {
    // Never set: the defaults, the open node the centre; nothing to keep.
    let s = restore(empty(), { open: [] });
    expect(s.forces).toEqual(DEFAULT_FORCES);
    expect(s.centring).toBe(true);
    expect(viewOf(s).forces).toBeUndefined();
    expect(viewOf(s).centring).toBeUndefined();
    // Set: each within its range, only the one changed kept.
    s = setGraphForces(s, { repulsion: 9999 });
    expect(s.forces).toEqual({ ...DEFAULT_FORCES, repulsion: FORCE_RANGES.repulsion.max });
    expect(setGraphForces(s, { repulsion: 9999 })).toBe(s);
    s = setGraphCentring(s, false);
    expect(viewOf(s)).toMatchObject({ forces: { repulsion: FORCE_RANGES.repulsion.max }, centring: false });
    // Back: what was kept comes back, what is not a force reads as nothing.
    const back = restore(empty(), { open: [], forces: { centre: 0.2, spin: 3, link: "x" as never }, centring: false });
    expect(back.forces).toEqual({ ...DEFAULT_FORCES, centre: 0.2 });
    expect(back.centring).toBe(false);
    // The defaults again: nothing kept.
    expect(viewOf(setGraphCentring(setGraphForces(back, DEFAULT_FORCES), true))).toMatchObject({ forces: undefined, centring: undefined });
  });

  it("hides the files by default, and keeps them shown when the user shows them", () => {
    let s = restore(empty(), { open: [] });
    expect(s.files).toBe(false);
    expect(viewOf(s).fileNodes).toBeUndefined();
    expect(setGraphFiles(s, false)).toBe(s);
    s = setGraphFiles(s, true);
    expect(viewOf(s).fileNodes).toBe(true);
    expect(restore(empty(), viewOf(s)).files).toBe(true);
    expect(restore(empty(), { open: [], fileNodes: "yes" as never }).files).toBe(false);
  });
});
