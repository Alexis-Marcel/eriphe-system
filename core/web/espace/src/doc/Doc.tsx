import { useMemo } from "react";
import { stamp } from "../a2ui/format";
import { type Wiki } from "../a2ui/markdown";
import { askLine, label, tick, type NodePage } from "../data/api";
import { useGraph } from "../data/store";
import { useWords } from "../i18n";
import { arrived, openAt, type Anchor } from "../page/anchor";
import { PageBody, type BodyProps } from "../page/Body";
import { usePageSlots } from "../page/items";
import { FileView } from "./FileView";
import { Props } from "./Props";

// Doc draws a node's page: its body as a Markdown page (page/Body.tsx),
// by the page's own renderer, which makes no HTML of it; on the last
// version of a node on the graph, a task's box ticks (eriphe-core writes
// its line, on the node's last version) and an ask: link asks
// (eriphe-core reads its words again in the page it keeps,
// web_gestures.go); on an older version nothing is sent.
// A [[link]] of its text opens the node eriphe-core resolved it to
// (page.refs) beside the page (onOpen), named as the graph names it now;
// a link to a passage ([[Title#page=7]]) opens it there (page/anchor.ts).
// Its lines carry what eriphe-core places there (page/items.tsx): the
// cards on the rows of the items it references, a card: link's card, an
// item opened below its row.
//
// The page of a node that carries a file shows the file first (FileView,
// at the anchor a link asked for), then what it is (its description), its
// tags and properties, its notes (its body), the nodes it is cited in,
// and the versions that brought a file: choosing one shows that version,
// its file as it was (onVersion).
export function Doc({ page, latest, live, onOpen, at, onVersion }: { page: NodePage; latest: boolean; live: boolean; onOpen?: (id: string) => void; at?: Anchor; onVersion?: (n: number) => void }) {
  const { t } = useWords();
  const nodes = useGraph((s) => s.nodes);
  const wiki = useMemo<Wiki>(() => {
    const external = t("espace.external");
    return {
      find: (name) => {
        const r = page.refs?.[name];
        if (!r) return undefined;
        const n = nodes[r.id];
        const title = (n ? n.title : r.title) || external;
        const marked = n ? n.titleExternal : r.titleExternal;
        return { id: r.id, title, named: true, external: Boolean(marked), archived: r.archived, file: r.file };
      },
      open: (id, anchor) => {
        if (anchor) openAt(id, anchor);
        onOpen?.(id);
      },
      none: t("espace.wiki.none"),
      archived: (title) => t("espace.wiki.archived", title),
      external: t("espace.title.external"),
    };
  }, [page, nodes, onOpen, t]);
  const id = page.node.id;
  const acts = latest && live;
  const onTick = useMemo<BodyProps["tick"]>(() => (acts ? (it, line, to) => tick(id, it.line, line, to).catch(() => false) : undefined), [acts, id]);
  const onAsk = useMemo<BodyProps["ask"]>(() => (acts ? (line, n) => void askLine(id, line, n).catch(() => undefined) : undefined), [acts, id]);
  // What eriphe-core places on its lines: cards on the rows of the items
  // it references, cards placed by card: links, the original of an item
  // opened below its row (page/items.tsx).
  const slots = usePageSlots(page, latest, live);
  const body = page.body.trim() ? <PageBody body={page.body} wiki={wiki} tick={onTick} ask={onAsk} slots={slots} /> : null;
  if (page.file)
    return (
      <>
        <FileView file={page.file} name={page.node.title ?? ""} at={at} onArrived={(n) => arrived(id, n)} />
        {page.description && <p className="pg-desc">{page.description}</p>}
        <Props page={page} />
        {body && (
          <section className="pg-sec pg-notes">
            <h3>{t("espace.file.notes")}</h3>
            {body}
          </section>
        )}
        <Cited page={page} onOpen={onOpen} />
        <FileVersions page={page} onVersion={onVersion} />
      </>
    );
  if (!body)
    return (
      <>
        <Props page={page} />
        <p className="pg-empty">{t("espace.page.empty")}</p>
      </>
    );
  return (
    <>
      <Props page={page} />
      {body}
    </>
  );
}

// Cited are the nodes that link a file's node, each opening its page.
function Cited({ page, onOpen }: { page: NodePage; onOpen?: (id: string) => void }) {
  const { t } = useWords();
  const nodes = useGraph((s) => s.nodes);
  if (!page.cited?.length) return null;
  return (
    <section className="pg-sec pg-cited">
      <h3>{t("espace.file.cited")}</h3>
      <p>
        {page.cited.map((c, i) => {
          const n = nodes[c.id];
          const title = (n ? n.title : c.title) || t("espace.external");
          const marked = n ? n.titleExternal : c.titleExternal;
          return (
            <span key={c.id}>
              {i > 0 && " · "}
              <button type="button" className={`a2-wiki${marked ? " ext" : ""}`} data-node={c.id} title={marked ? `${title} ⚠ ${t("espace.title.external")}` : title} onClick={() => onOpen?.(c.id)}>
                {title}
                {marked && <span aria-hidden="true"> ⚠</span>}
              </button>
            </span>
          );
        })}
      </p>
    </section>
  );
}

// FileVersions are the versions of a file's node that brought a file, the
// newest first, when there are more than one: choosing one shows it.
function FileVersions({ page, onVersion }: { page: NodePage; onVersion?: (n: number) => void }) {
  const { t, lang } = useWords();
  const vs = page.versions.filter((v) => v.file).reverse();
  if (vs.length < 2) return null;
  // The version that brought the file shown: the newest not after it.
  const shown = vs.find((v) => v.n <= page.version)?.n;
  return (
    <section className="pg-sec pg-fversions">
      <h3>{t("espace.file.versions")}</h3>
      <ol>
        {vs.map((v) => (
          <li key={v.n}>
            <button type="button" className="linkish" aria-current={v.n === shown ? "true" : undefined} onClick={() => onVersion?.(v.n)}>
              {t("espace.file.version", label(v.n, page.shift), stamp(lang, v.at))}
            </button>
          </li>
        ))}
      </ol>
    </section>
  );
}
