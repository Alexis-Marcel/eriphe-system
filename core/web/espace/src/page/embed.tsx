import type { WikiTarget } from "../a2ui/markdown";
import { fileWhat } from "../doc/FileView";
import { PdfThumb } from "../doc/PdfView";
import { useWords } from "../i18n";

// FileEmbed is a file node embedded in another page (![[Title]] on a line
// of its own), compact: an image whole, a PDF's first page, a video or a
// recording ready to play, a text by its name; its title, what it is and
// its size under it. A click on its title (on an image or a PDF's page,
// the picture itself) opens the file's page beside, at the anchor the
// embed names (![[Title#page=7]]).
export function FileEmbed({ to, at, open }: { to: WikiTarget & { file: NonNullable<WikiTarget["file"]> }; at?: string; open: (id: string, at?: string) => void }) {
  const { t, lang } = useWords();
  const f = to.file;
  const kind = f.kind ?? (f.image ? "image" : "text");
  const go = () => open(to.id, at);
  const name = (
    <button type="button" className={`a2-wiki md-embed-name${to.external ? " ext" : ""}`} data-node={to.id} title={t("espace.file.open", to.title)} onClick={go}>
      {to.title}
      {to.external && <span aria-hidden="true"> ⚠</span>}
    </button>
  );
  const what = fileWhat(lang, t, f);
  if (kind === "image")
    return (
      <figure className="md-embed md-embed-image">
        <button type="button" className="md-embed-open" onClick={go} aria-label={t("espace.file.open", to.title)}>
          <img src={f.src} alt={to.title} loading="lazy" />
        </button>
      </figure>
    );
  return (
    <figure className={`md-embed-file md-embed-${kind}`}>
      {kind === "pdf" && (
        <button type="button" className="md-embed-thumb" onClick={go} aria-label={t("espace.file.open", to.title)}>
          <PdfThumb src={f.src} name={to.title} />
        </button>
      )}
      {kind === "video" && <video className="md-embed-video-el" src={f.src} controls preload="metadata" />}
      {kind === "audio" && <audio className="md-embed-audio-el" src={f.src} controls preload="metadata" />}
      <figcaption>
        {name}
        {what && <small>{what}</small>}
      </figcaption>
    </figure>
  );
}
