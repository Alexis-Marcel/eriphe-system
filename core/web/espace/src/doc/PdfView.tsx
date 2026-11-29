import { useEffect, useRef, useState } from "react";
import { useWords } from "../i18n";

// PdfView is a node's PDF in its page: its pages one under the other, the
// width of the page. The bytes come from eriphe-core's signed address of
// the node's file (web_node_files.go), which serves a PDF as a download:
// the page draws it itself (pdf.ts, loaded only now), so nothing of the
// PDF ever runs in the workspace's origin. Should it not draw (a damaged
// file), the link to download it stays.
//
// caption: a link that downloads it above it (a PDF a property links; a
// file's page has its own, FileView). nav: page by page, the page shown
// and how many, ◀ ▶ (a file's page); at, with its count n: the page a link
// asked for ([[Title#page=7]]), gone to once it is drawn, again when the
// same link is followed again; done once there (the anchor is spent: the
// page opened again, or another version shown, starts at its first page).
export function PdfView({ src, name, caption = true, nav = false, at }: { src: string; name: string; caption?: boolean; nav?: boolean; at?: { page: number; n: number; done?: () => void } }) {
  const { t } = useWords();
  const box = useRef<HTMLDivElement>(null);
  const [state, setState] = useState<"loading" | "shown" | "failed">("loading");
  const [pages, setPages] = useState(0);
  const [current, setCurrent] = useState(1);
  useEffect(() => {
    let gone = false;
    let stop = () => {};
    setState("loading");
    (async () => {
      const res = await fetch(src, { credentials: "same-origin" });
      if (!res.ok) throw new Error(`${res.status}`);
      const data = await res.arrayBuffer();
      const { showPdf } = await import("./pdf");
      if (gone || !box.current) return;
      const shown = await showPdf(data, box.current);
      if (gone) return shown.stop();
      stop = shown.stop;
      setPages(shown.pages);
      setState("shown");
    })().catch(() => !gone && setState("failed"));
    return () => {
      gone = true;
      stop();
      box.current?.replaceChildren();
    };
  }, [src]);

  // go shows page n at the top of what scrolls it (the page's body in the
  // graph, the stage in full screen; the screen on a phone's list).
  const go = (n: number) => {
    const c = box.current?.querySelector<HTMLElement>(`[data-page="${n}"]`);
    if (!c) return;
    setCurrent(n);
    const body = scroller(c);
    if (!body) return c.scrollIntoView?.({ block: "start" });
    body.scrollTop += c.getBoundingClientRect().top - body.getBoundingClientRect().top - 8;
    // The page bar stays over the top, where it sticks: the page under it.
    const bar = box.current?.parentElement?.querySelector<HTMLElement>(".pg-pnav");
    if (bar) body.scrollTop += c.getBoundingClientRect().top - bar.getBoundingClientRect().bottom - 8;
  };
  const asked = at && at.page > 0 ? at : undefined;
  useEffect(() => {
    if (state !== "shown" || !asked) return;
    go(Math.min(asked.page, pages || asked.page));
    asked.done?.();
  }, [state, asked?.page, asked?.n]);

  // The page shown: the last whose top passed the middle of the screen.
  useEffect(() => {
    if (!nav || state !== "shown" || !box.current) return;
    const body = scroller(box.current) ?? window;
    const seen = () => {
      const cs = box.current?.querySelectorAll<HTMLElement>("[data-page]");
      if (!cs?.length) return;
      const top = body instanceof HTMLElement ? body.getBoundingClientRect().top : 0;
      const h = body instanceof HTMLElement ? body.clientHeight : innerHeight;
      let n = 1;
      for (const c of cs) if (c.getBoundingClientRect().top - top < h / 2) n = Number(c.dataset.page);
      setCurrent(n);
    };
    body.addEventListener("scroll", seen, { passive: true });
    return () => body.removeEventListener("scroll", seen);
  }, [nav, state]);

  return (
    <figure className="pg-pdf" data-state={state} data-page={nav && state === "shown" ? current : undefined}>
      {caption && (
        <figcaption>
          <a className="pg-file" href={src} download={`${name}.pdf`}>
            {name} · {t("espace.props.file")}
          </a>
        </figcaption>
      )}
      {nav && state === "shown" && pages > 1 && (
        <div className="pg-pnav" role="group" aria-label={name}>
          <button type="button" className="icon" disabled={current <= 1} onClick={() => go(current - 1)} aria-label={t("espace.file.prev")} title={t("espace.file.prev")}>
            ◀
          </button>
          <span className="pg-pnav-at">{t("espace.file.page", current, pages)}</span>
          <button type="button" className="icon" disabled={current >= pages} onClick={() => go(current + 1)} aria-label={t("espace.file.next")} title={t("espace.file.next")}>
            ▶
          </button>
        </div>
      )}
      <div ref={box} className="pg-pdf-pages" aria-label={name} hidden={state === "failed"} />
      {state === "failed" && !caption && <p className="pg-empty">{t("espace.file.failed")}</p>}
    </figure>
  );
}

// scroller is the nearest box above el that scrolls; null when only the
// screen does.
function scroller(el: HTMLElement): HTMLElement | null {
  for (let p = el.parentElement; p && p !== document.body; p = p.parentElement) {
    if (/(auto|scroll)/.test(getComputedStyle(p).overflowY)) return p;
  }
  return null;
}

// PdfThumb is a PDF's first page, small, drawn once it nears the screen:
// a page that embeds many PDFs fetches only those seen.
export function PdfThumb({ src, name }: { src: string; name: string }) {
  const box = useRef<HTMLDivElement>(null);
  const [seen, setSeen] = useState(false);
  const [state, setState] = useState<"waiting" | "loading" | "shown" | "failed">("waiting");
  useEffect(() => {
    const el = box.current;
    if (!el) return;
    if (typeof IntersectionObserver === "undefined") return setSeen(true);
    const io = new IntersectionObserver((xs) => {
      if (xs.some((x) => x.isIntersecting)) {
        io.disconnect();
        setSeen(true);
      }
    });
    io.observe(el);
    return () => io.disconnect();
  }, []);
  useEffect(() => {
    if (!seen) return;
    let gone = false;
    let stop = () => {};
    setState("loading");
    (async () => {
      const res = await fetch(src, { credentials: "same-origin" });
      if (!res.ok) throw new Error(`${res.status}`);
      const data = await res.arrayBuffer();
      const { showPdf } = await import("./pdf");
      if (gone || !box.current) return;
      const shown = await showPdf(data, box.current, true);
      if (gone) return shown.stop();
      stop = shown.stop;
      setState("shown");
    })().catch(() => !gone && setState("failed"));
    return () => {
      gone = true;
      stop();
      box.current?.replaceChildren();
    };
  }, [seen, src]);
  return <div ref={box} className="md-embed-thumb-page" data-state={state} aria-label={name} />;
}
