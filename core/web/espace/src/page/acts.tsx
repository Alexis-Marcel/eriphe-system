import { useEffect, useMemo, useState, type ReactNode } from "react";
import { Icon } from "../a2ui/icons";
import { InlineYes } from "../a2ui/inline";
import { actYes, composeAct, type ActItem, type NodePage, type PageAct } from "../data/api";
import { useWords } from "../i18n";
import { readPage, type MdItem, type PageLink } from "./read";

// An action the page places (do:, page_acts.go): alone under a heading,
// on the heading's items; on an item's line, on that item alone, a button
// on its row. The page says where it is, eriphe-core composes it from the
// page as stored (the references in its scope to its tool's server's
// items, the ticked ones left out, each as its server read it) and says
// it in its own words, never the link's: what its Oui does, and each
// argument the link fixes (do:mail/move?to=archive: Destination, the
// archive). A heading's line carries its Oui; each row it acts on carries
// a box, ticked: the user unticks what stays. Oui sends the ids ticked
// with the line as the page read it and which do: of the line it is;
// eriphe-core reads the page again and runs only those still in its
// scope, as one card said yes to, whose state the line then shows
// (running, done). Nothing is kept before the yes: an older version, or a
// do: that acts on nothing, is its words, quiet (why in its tooltip).

export type PageActs = {
  // link draws the nth do: of its line where it is; undefined: as its words.
  link: (l: PageLink, n: number) => ReactNode | undefined;
  // item draws the boxes of a row a heading's do: acts on.
  item: (it: MdItem) => ReactNode;
  // item an act names on line ln by its reference's label: its words as
  // its server read them (a warning when the page's do not say them).
  ref: (label: string, ln: number) => ActItem | undefined;
};

// actKey names a do: of the page: its line and its rank on the line.
const actKey = (line: number, n: number) => `${line}.${n}`;

export function usePageActs(page: NodePage, latest: boolean): PageActs {
  const id = page.node.id;
  const body = page.body ?? "";
  // Each do: of the page with its rank on its line.
  const links = useMemo(() => {
    if (!latest) return [];
    const out: { l: PageLink; n: number }[] = [];
    const seen = new Map<number, number>();
    for (const l of readPage(body).links) {
      if (l.kind !== "do") continue;
      const n = seen.get(l.line) ?? 0;
      seen.set(l.line, n + 1);
      out.push({ l, n });
    }
    return out;
  }, [body, latest]);
  const [acts, setActs] = useState<Map<string, PageAct>>(() => new Map());
  const [left, setLeft] = useState<Map<string, Set<string>>>(() => new Map());
  const [done, setDone] = useState<Map<string, string>>(() => new Map());
  // Composed again for each version of the page (its items read by their
  // server), not at each of its moves.
  const version = page.version;
  useEffect(() => {
    if (!links.length) {
      setActs(new Map());
      return;
    }
    let live = true;
    const lines = body.replace(/\r\n/g, "\n").split("\n");
    void Promise.all(links.map(({ l, n }) => composeAct(id, l.line, lines[l.line - 1] ?? "", n).catch(() => null))).then((xs) => {
      if (!live) return;
      const m = new Map<string, PageAct>();
      xs.forEach((a, i) => a && m.set(actKey(links[i].l.line, links[i].n), a));
      setActs(m);
    });
    return () => {
      live = false;
    };
  }, [id, body, version, links]);
  // What a yes did shows until the page's text changes (its skill wrote
  // it again).
  useEffect(() => setDone(new Map()), [id, body]);

  return useMemo<PageActs>(() => {
    const toggle = (key: string, ids: string[], on: boolean) =>
      setLeft((m) => {
        const s = new Set(m.get(key));
        for (const x of ids) if (on) s.delete(x);
        else s.add(x);
        return new Map(m).set(key, s);
      });
    const ran = (key: string, card: string, ids: string[]) => {
      setDone((m) => new Map(m).set(key, card));
      setActs((m) => {
        const a = m.get(key);
        return a ? new Map(m).set(key, { ...a, items: a.items.filter((it) => !ids.includes(it.id)), acts: a.bare ? [] : a.acts }) : m;
      });
    };
    return {
      link: (l, n) => {
        if (l.kind !== "do") return undefined;
        const key = actKey(l.line, n);
        const a = acts.get(key);
        if (!a) return undefined;
        return <DoLine id={id} k={key} l={l} a={a} left={left.get(key)} card={done.get(key) ?? a.card} ran={ran} />;
      },
      item: (it) => {
        const out: ReactNode[] = [];
        for (const [key, a] of acts) {
          if (a.item || a.bare || a.refused) continue; // one item's: its button is its row's
          const mine = a.items.filter((x) => x.row === it.line);
          if (!mine.length) continue;
          const ids = mine.map((x) => x.id);
          const off = left.get(key);
          const on = ids.some((x) => !off?.has(x));
          out.push(<DoTick key={key} ln={a.line} items={mine} on={on} toggle={(v) => toggle(key, ids, v)} />);
        }
        return out.length ? <>{out}</> : null;
      },
      ref: (label, ln) => {
        for (const a of acts.values()) {
          const x = a.items.find((it) => it.line === ln && it.label === label);
          if (x) return x;
        }
        return undefined;
      },
    };
  }, [id, acts, left, done]);
}

// DoTick is a row's box for a do: of its heading: ticked, it goes with
// the Oui; unticked, it stays.
function DoTick({ ln, items, on, toggle }: { ln: number; items: ActItem[]; on: boolean; toggle: (on: boolean) => void }) {
  const { t } = useWords();
  const name = items.map((x) => x.title || x.label).join(", ");
  return (
    <input
      type="checkbox"
      className="a2-tick md-do-tick"
      data-do={ln}
      checked={on}
      onChange={(e) => toggle(e.target.checked)}
      onClick={(e) => e.stopPropagation()}
      aria-label={t("espace.batch.keep", name)}
      title={t("espace.batch.keep", name)}
    />
  );
}

// DoArgs are the arguments a do: fixes, in code's words: each by its
// name and value as its tool declares them, the value as written beside
// when those words say it otherwise (named, shortened): all of it, seen.
function DoArgs({ a }: { a: PageAct }) {
  const { t } = useWords();
  if (!a.args?.length) return null;
  return (
    <span className="md-do-args">
      {a.args.map((x, i) => (
        <span key={i} className="md-do-arg">
          {t("espace.md.do.arg", x.name, x.value)}
          {x.raw && <code className="md-do-raw">{x.raw}</code>}
        </span>
      ))}
    </span>
  );
}

// DoLine is a do: where it is written: what Oui does to the items ticked
// (to its item, on an item's line), in code's words, with the arguments
// it fixes, and its Oui; once said yes, its card's state.
function DoLine({ id, k, l, a, left, card, ran }: { id: string; k: string; l: PageLink; a: PageAct; left?: Set<string>; card?: string; ran: (key: string, card: string, ids: string[]) => void }) {
  const { t } = useWords();
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState("");
  const quiet = (why: string) => (
    <span className={`md-link md-link-do md-do-quiet`} data-line={l.line} data-n={a.n ?? 0} title={why}>
      {l.label}
    </span>
  );
  const said = card && <InlineYes refText={card} where={{ surfaceId: `${id}--page`, componentId: `do-${k}` }} />;
  const n = a.bare ? (a.acts?.length ? 1 : 0) : a.items.filter((x) => !left?.has(x.id)).length;
  if (said && (a.refused || !n))
    return (
      <span className="md-do" data-line={l.line} data-n={a.n ?? 0}>
        {said}
      </span>
    );
  if (a.refused) return quiet(a.why ?? "");
  if (a.bare && !n) return quiet(t("espace.md.do.made"));
  if (!a.bare && !a.items.length) return quiet(t(a.item ? "espace.md.do.here" : "espace.md.do.none"));
  const going = a.items.filter((x) => !left?.has(x.id));
  const kept = a.items.length - going.length;
  const say = n ? (a.acts?.[n - 1] ?? "") : t("espace.md.do.nothing");
  const verb = n ? (a.verbs?.[n - 1] ?? "") : (a.verbs?.[0] ?? "");
  const yes = async () => {
    if (busy || !n) return;
    setBusy(true);
    setFailed("");
    const ids = going.map((x) => x.id);
    const r = await actYes(id, a.line, a.text, ids, a.n ?? 0).catch(() => ({ error: t("espace.a2.proposal.failed") }) as { card?: string; error?: string });
    setBusy(false);
    if (r.card) ran(k, r.card, ids);
    else setFailed(r.error || t("espace.a2.proposal.failed"));
  };
  return (
    <span className={`a2-inline md-do${a.item ? " md-do-row" : ""}`} data-line={l.line} data-n={a.n ?? 0} aria-label={say}>
      {said}
      {a.tainted && (
        <span className="a2-inline-ext" title={t("espace.a2.proposal.tainted")}>
          <Icon name="warning" />
          <span className="sr-only">{t("espace.a2.proposal.tainted")}</span>
        </span>
      )}
      <span className="a2-inline-what" title={t(a.item ? "espace.md.do.row" : "espace.md.do.what")}>
        {say}
      </span>
      <DoArgs a={a} />
      {kept > 0 && <span className="md-do-kept">{t("espace.batch.kept", kept)}</span>}
      <button type="button" className={`btn a2-button a2-button-primary a2-inline-yes${busy ? " is-busy" : ""}`} disabled={busy || !n} title={say} aria-busy={busy} onClick={yes}>
        {verb}
      </button>
      {failed && (
        <span className="a2-proposal-failed" role="alert">
          {failed}
        </span>
      )}
    </span>
  );
}
