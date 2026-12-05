import { describe, expect, it } from "vitest";
import { shownLabels, type LabelBox } from "./labels";

const box = (id: string, r: number, x: number, y: number, w = 100): LabelBox => ({ id, r, l: x - w / 2, t: y, rt: x + w / 2, b: y + 18 });

describe("the labels", () => {
  it("show a bigger node's label where two would overlap, and every label that has room", () => {
    const shown = shownLabels([box("small", 10, 0, 0), box("big", 30, 40, 5), box("far", 10, 500, 0)], new Set());
    expect([...shown].sort()).toEqual(["big", "far"]);
  });

  it("always show the ones kept (the node hovered and its neighbours), first", () => {
    const shown = shownLabels([box("small", 10, 0, 0), box("big", 30, 40, 5)], new Set(["small"]));
    expect([...shown]).toEqual(["small"]);
  });

  it("show both labels kept even where they overlap", () => {
    expect(shownLabels([box("a", 10, 0, 0), box("b", 30, 10, 0)], new Set(["a", "b"])).size).toBe(2);
  });
});
