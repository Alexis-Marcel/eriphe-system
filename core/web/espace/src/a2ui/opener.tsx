import type { Opened } from "../data/api";
import { useWords } from "../i18n";
import { stamp } from "./format";
import { Icon } from "./icons";

// An item a page references, opened in place below its line
// (page/items.tsx, item_open.go): eriphe-core reads it with its server's
// read tool, the first time it is opened (a read that needs the user's
// yes is not made: a line says to ask Eriphe, who proposes it on a card).
// Opening is never a yes, and no card comes with it: a card on items
// waits where its page places it, once.
// It reads as a letter: who and when, quietly, on one line; its subject;
// its text, shown as text, never as HTML. One « détails » at the foot
// holds the item as read. Someone else's words are marked once, by the
// page's head (its ⚠): nothing here repeats it.

// OpenState is a row's: open or not, and what was read.
// pending is the read under way, kept with it: a row drawn again while it
// reads (the page read again) takes it up.
export type OpenState = { open: boolean; read?: Opened; loading?: boolean; pending?: Promise<Opened> };

// A sender as a letter's head says it: "Sam <sam@example.org>" is Sam, the
// address beside, quieter; anything else as it is.
export function sender(from: string): { name: string; address?: string } {
  const m = /^\s*"?([^"<]*?)"?\s*<([^<>@\s]+@[^<>\s]+)>\s*$/.exec(from);
  return m && m[1] ? { name: m[1], address: m[2] } : { name: from };
}

// OpenedView is an item opened, as read (st), below a page's line
// (page/items.tsx). marked: the page's head already says someone else's
// words; named: the page's words for it, said with a warning when
// eriphe-core finds they do not say the item read (misleading).
export function OpenedView({ st, marked, named }: { st: OpenState; marked: boolean; named?: string }) {
  const { t, lang } = useWords();
  const r = st.read;
  if (st.loading || !r) return <p className="a2-openwait" role="status">{t("espace.open.loading")}</p>;
  if (r.error) return <p className="a2-openfail" role="status">{r.error}</p>;
  const who = r.from ? sender(r.from) : null;
  const when = r.date ? stamp(lang, r.date) || r.date : "";
  // Someone else's words on a page not marked as such (the page's head says it
  // otherwise): a small amber sign, its sentence on hover.
  const taint = r.external && !marked && (
    <span className="a2-taint" role="img" title={t("espace.external.why")} aria-label={t("espace.external.why")}>
      <Icon name="warning" />
    </span>
  );
  return (
    <article className="a2-read">
      {(who || when || taint) && (
        <header className="a2-read-head">
          {taint}
          {who && (
            <span className="a2-read-from" title={r.from}>
              {who.name}
              {who.address && <span className="a2-read-addr">{who.address}</span>}
            </span>
          )}
          {when && (
            <time className="a2-read-date" dateTime={r.date} title={r.date}>
              {when}
            </time>
          )}
        </header>
      )}
      {r.misleading && named && (
        <p className="a2-read-lie" role="note">
          <Icon name="warning" /> {t("espace.open.misleading", named)}
        </p>
      )}
      {r.title && <h4 className="a2-read-title">{r.title}</h4>}
      {r.body && <div className="a2-read-text">{r.body}</div>}
      {r.raw && (
        <details className="a2-read-more">
          <summary>{t("espace.open.more")}</summary>
          <section>
            <h5>{t("espace.open.raw")}</h5>
            <pre>{r.raw}</pre>
          </section>
        </details>
      )}
    </article>
  );
}
