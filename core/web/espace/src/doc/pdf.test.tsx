// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { NodePage } from "../data/api";
import { makeT, WordsContext } from "../i18n";
import strings from "../strings.json";
import { Props } from "./Props";
import { Doc } from "./Doc";
import type { Anchor } from "../page/anchor";
import { MAX_SIDE, pageScale } from "./pdfScale";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

// pdf.js itself is not run here (no canvas in jsdom): the browser test
// draws a real PDF (e2e/attach-pdf.spec.ts). Here, the page shows a
// node's PDF with its viewer and its download link, and its picture as a
// picture.
let pagesOf = 1;
const shown = vi.fn(async (_data: ArrayBuffer, box: HTMLElement, first?: boolean) => {
  for (let n = 1; n <= (first ? 1 : pagesOf); n++) {
    const c = document.createElement("canvas");
    c.className = "pg-pdf-page";
    c.dataset.page = String(n);
    box.append(c);
  }
  return { pages: pagesOf, stop: stopped };
});
const stopped = vi.fn();
vi.mock("./pdf", () => ({ showPdf: (d: ArrayBuffer, b: HTMLElement, first?: boolean) => shown(d, b, first) }));

const pdfSrc = "/espace/files/f1?s=x";
const page = {
  props: [
    { key: "photo", value: "[[photo]]", kind: "text", media: [{ src: "/espace/files/f2?s=y", image: true }] },
    { key: "recette", value: "[[recette]]", kind: "text", media: [{ src: pdfSrc, image: false }] },
  ],
} as unknown as NodePage;

describe("a node's PDF in its page", () => {
  let host: HTMLDivElement;
  let root: Root;
  beforeEach(() => {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });
  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
    shown.mockClear();
    stopped.mockClear();
  });

  const mount = async () => {
    const t = makeT(strings.fr as Record<string, string>);
    await act(async () => {
      root.render(
        <WordsContext.Provider value={{ t, lang: "fr" }}>
          <Props page={page} />
        </WordsContext.Provider>,
      );
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  };

  it("draws it from its address, under a link that downloads it", async () => {
    const fetched = vi.fn(async () => new Response(new Uint8Array([37, 80, 68, 70]), { status: 200 }));
    vi.stubGlobal("fetch", fetched);
    await mount();
    expect(fetched).toHaveBeenCalledWith(pdfSrc, { credentials: "same-origin" });
    const fig = host.querySelector("figure.pg-pdf")!;
    expect(fig.getAttribute("data-state")).toBe("shown");
    expect(fig.querySelectorAll("canvas.pg-pdf-page")).toHaveLength(1);
    const link = fig.querySelector("a.pg-file")!;
    expect(link.getAttribute("href")).toBe(pdfSrc);
    expect(link.getAttribute("download")).toBe("recette.pdf");
    expect(link.textContent).toBe("recette · télécharger");
    // the picture stays a picture
    expect(host.querySelector("img.pg-picture")!.getAttribute("alt")).toBe("photo");
    act(() => root.unmount());
    expect(stopped).toHaveBeenCalled();
    root = createRoot(host);
  });

  it("keeps the link alone when the file does not come", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response("no such media", { status: 404 })));
    await mount();
    const fig = host.querySelector("figure.pg-pdf")!;
    expect(fig.getAttribute("data-state")).toBe("failed");
    expect(shown).not.toHaveBeenCalled();
    expect((fig.querySelector(".pg-pdf-pages") as HTMLElement).hidden).toBe(true);
    expect(fig.querySelector("a.pg-file")).not.toBeNull();
  });
});

// A file node's page: its PDF first, page by page, at the page a link
// asked for; its description, notes, the nodes it is cited in, and the
// versions that brought a file, each showing its version.
describe("a file node's page", () => {
  let host: HTMLDivElement;
  let root: Root;
  beforeEach(() => {
    host = document.createElement("div");
    host.className = "pg-body";
    document.body.append(host);
    root = createRoot(host);
    pagesOf = 8;
    vi.stubGlobal("fetch", vi.fn(async () => new Response(new Uint8Array([37, 80, 68, 70]), { status: 200 })));
  });
  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
    shown.mockClear();
    pagesOf = 1;
  });

  const filePage = {
    node: { id: "c1", title: "Contrat de location" },
    version: 3,
    versions: [
      { n: 1, author: "brain", at: "2026-02-20T10:00:00Z", file: true },
      { n: 2, author: "user", at: "2026-02-21T10:00:00Z" },
      { n: 3, author: "brain", at: "2026-03-03T10:00:00Z", file: true },
    ],
    body: "Préavis de trois mois (article 7).\n",
    cards: [],
    refs: {},
    file: { src: "/espace/files/c1?s=z", image: false, kind: "pdf", type: "application/pdf", ext: "pdf", size: 1468006 },
    description: "Bail de l'appartement",
    cited: [{ id: "n9", title: "Déménagement 2027" }],
  } as unknown as NodePage;

  const mount = async (at?: Anchor, onVersion?: (n: number) => void, onOpen?: (id: string) => void) => {
    const t = makeT(strings.fr as Record<string, string>);
    await act(async () => {
      root.render(
        <WordsContext.Provider value={{ t, lang: "fr" }}>
          <Doc page={filePage} latest live={false} at={at} onVersion={onVersion} onOpen={onOpen} />
        </WordsContext.Provider>,
      );
    });
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  };

  it("shows the file first, then what it is, its notes, where it is cited and its versions", async () => {
    const picked = vi.fn();
    const opened = vi.fn();
    await mount(undefined, picked, opened);
    const stage = host.querySelector(".pg-file-stage")!;
    expect(stage.getAttribute("data-kind")).toBe("pdf");
    expect(host.firstElementChild).toBe(stage);
    expect(stage.querySelector(".pg-pnav-at")!.textContent).toBe("page 1 / 8");
    expect(stage.querySelector(".pg-file-what")!.textContent).toBe("PDF · 1,4 Mo");
    expect(stage.querySelector("a.pg-file")!.getAttribute("download")).toBe("Contrat de location.pdf");
    expect(host.querySelector(".pg-desc")!.textContent).toBe("Bail de l'appartement");
    expect(host.querySelector(".pg-notes")!.textContent).toContain("Préavis de trois mois");
    const cited = host.querySelector<HTMLButtonElement>(".pg-cited .a2-wiki")!;
    expect(cited.textContent).toBe("Déménagement 2027");
    await act(async () => cited.click());
    expect(opened).toHaveBeenCalledWith("n9");
    const vs = [...host.querySelectorAll<HTMLButtonElement>(".pg-fversions button")];
    expect(vs.map((b) => b.textContent?.split(" · ")[0])).toEqual(["v3", "v1"]);
    expect(vs[0].getAttribute("aria-current")).toBe("true");
    await act(async () => vs[1].click());
    expect(picked).toHaveBeenCalledWith(1);
  });

  it("opens at the page a link asks for, and goes page by page", async () => {
    await mount({ at: "page=7", n: 1 });
    const fig = host.querySelector("figure.pg-pdf")!;
    expect(fig.getAttribute("data-page")).toBe("7");
    expect(host.querySelector(".pg-pnav-at")!.textContent).toBe("page 7 / 8");
    await act(async () => host.querySelector<HTMLButtonElement>(`.pg-pnav button[aria-label="Page suivante"]`)!.click());
    expect(fig.getAttribute("data-page")).toBe("8");
    expect(host.querySelector<HTMLButtonElement>(`.pg-pnav button[aria-label="Page suivante"]`)!.disabled).toBe(true);
  });
});

describe("pageScale", () => {
  it("fills the box on a sharp screen", () => {
    expect(pageScale(595, 700, 2)).toBeCloseTo(1400 / 595);
    expect(pageScale(595, 700, 0.5)).toBeCloseTo(700 / 595); // never under one pixel a CSS pixel
  });
  it("caps the canvas", () => {
    expect(pageScale(100, 4000, 3) * 100).toBe(MAX_SIDE);
  });
  it("draws a page of no width at its own size", () => {
    expect(pageScale(0, 700, 2)).toBe(1);
    expect(pageScale(595, 0, 2)).toBe(1);
  });
});
