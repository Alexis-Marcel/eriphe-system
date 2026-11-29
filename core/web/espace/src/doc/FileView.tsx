import { useEffect, useRef, useState } from "react";
import { number } from "../a2ui/format";
import type { PageMedia } from "../data/api";
import { useWords, type Lang, type T } from "../i18n";
import { mediaTime, pdfPage, type Anchor } from "../page/anchor";
import { PdfView } from "./PdfView";

// FileView is the file a node carries, first on its page and large: a PDF
// page by page (PdfView), a video or a recording to play, an image whole,
// a text as it is; under it what it is (its type, its size), the link that
// downloads it, and full screen. Its bytes come from eriphe-core's signed
// address (web_node_files.go), never run in the workspace's origin: a PDF
// and a text are fetched and drawn by the page, a video, a recording and
// an image are shown by the browser's own elements. A link's anchor takes
// it there: a PDF's page (#page=7), a video's or a recording's time
// (#t=0:14, a media fragment).
export function FileView({ file, name, at, onArrived }: { file: PageMedia; name: string; at?: Anchor; onArrived?: (n: number) => void }) {
  const { t, lang } = useWords();
  const stage = useRef<HTMLElement>(null);
  const kind = file.kind ?? (file.image ? "image" : "text");
  const time = mediaTime(at);
  const src = time > 0 && (kind === "video" || kind === "audio") ? `${file.src}#t=${time}` : file.src;
  const full = typeof document !== "undefined" && document.fullscreenEnabled;
  return (
    <section className="pg-file-stage" ref={stage} data-kind={kind} aria-label={name}>
      {kind === "pdf" && <PdfView src={file.src} name={name} caption={false} nav at={at ? { page: pdfPage(at), n: at.n, done: () => onArrived?.(at.n) } : undefined} />}
      {kind === "video" && <video key={src} className="pg-video" src={src} controls preload="metadata" />}
      {kind === "audio" && <audio key={src} className="pg-audio" src={src} controls preload="metadata" />}
      {kind === "image" && <img className="pg-image" src={file.src} alt={name} />}
      {kind === "text" && <TextView src={file.src} />}
      <div className="pg-file-meta">
        <span className="pg-file-what">{fileWhat(lang, t, file)}</span>
        <a className="pg-file" href={file.src} download={`${name}.${file.ext ?? "bin"}`}>
          {t("espace.file.download")}
        </a>
        {full && (
          <button type="button" className="linkish pg-file-full" onClick={() => void stage.current?.requestFullscreen?.().catch(() => undefined)}>
            {t("espace.file.full")}
          </button>
        )}
      </div>
    </section>
  );
}

// textMost is the most of a text file the page shows; the rest is in the
// file it downloads.
const textMost = 256 << 10;

// TextView is a text file, as it is, its first textMost bytes.
function TextView({ src }: { src: string }) {
  const { t } = useWords();
  const [text, setText] = useState<string | null>(null);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    let gone = false;
    setText(null);
    setFailed(false);
    (async () => {
      const res = await fetch(src, { credentials: "same-origin" });
      if (!res.ok) throw new Error(`${res.status}`);
      const buf = await res.arrayBuffer();
      if (!gone) setText(new TextDecoder().decode(buf.slice(0, textMost)) + (buf.byteLength > textMost ? "\n…" : ""));
    })().catch(() => !gone && setFailed(true));
    return () => {
      gone = true;
    };
  }, [src]);
  if (failed) return <p className="pg-empty">{t("espace.file.failed")}</p>;
  return <pre className="pg-text">{text ?? ""}</pre>;
}

// fileWhat says what a file is: its type (its extension) and its size.
export function fileWhat(lang: Lang, t: T, f: PageMedia): string {
  const type = (f.ext ?? "").toUpperCase();
  const size = f.size ? fileSize(lang, t, f.size) : "";
  return [type, size].filter(Boolean).join(" · ");
}

// fileSize is a size in bytes as the user reads it: 1,4 Mo, 1.4 MB.
export function fileSize(lang: Lang, t: T, n: number): string {
  if (n >= 1 << 20) return t("espace.file.mb", number(lang, n / (1 << 20), 1));
  if (n >= 1 << 10) return t("espace.file.kb", number(lang, Math.round(n / (1 << 10))));
  return t("espace.file.b", number(lang, n));
}
