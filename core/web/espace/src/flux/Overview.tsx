import { since, stamp } from "../a2ui/format";
import { useNow } from "../a2ui/now";
import type { GraphNode, SubjectNext } from "../data/api";
import { useGraph } from "../data/store";
import { titleOf } from "../graph/model";
import { useWords } from "../i18n";
import { latest, moved, running } from "./model";

// Overview is where things stand, when no subject is in front or when the
// user asks: what waits for them, in the order it will come; what Eriphe
// works on. With nothing waiting, the notes that moved last, to go on with
// one. Back from an absence (left), what changed meanwhile too.
const LATEST = 5;

export function Overview({ left, waiting, onBring, onOpen }: { left?: string; waiting: SubjectNext[]; onBring: (id: number) => void; onOpen: (id: string) => void }) {
  const { t, lang } = useWords();
  const nodes = useGraph((s) => s.nodes);
  const now = useNow();
  const works = running(nodes), news = left ? moved(nodes, left, LATEST) : [], last = waiting.length ? [] : latest(nodes, LATEST);
  const row = (n: GraphNode, says?: string) => (
    <li key={n.id}>
      <button type="button" onClick={() => onOpen(n.id)}>
        <b>{titleOf(n, t("espace.external"))}</b>
        {says && <span>{says}</span>}
      </button>
    </li>
  );
  const aside = news.length > 0 || works.length > 0;
  return (
    <section className="fx-point" aria-label={t("espace.flux.point")}>
      <h1>{waiting.length === 0 ? t("espace.flux.point.none") : waiting.length === 1 ? t("espace.flux.point.one") : t("espace.flux.point.many", waiting.length)}</h1>
      <div className={aside ? "fx-cols" : "fx-cols one"}>
        <div>
          {waiting.length > 0 && (
            <>
              <h2>{t("espace.flux.point.order")}</h2>
              <ol>
                {waiting.map((s) => (
                  <li key={s.id}>
                    <button type="button" onClick={() => onBring(s.id)}>
                      <b>{s.title}</b>
                      {(s.awaits || s.later) && <span>{s.later ? t("espace.flux.later", s.awaits ?? "") : s.awaits}</span>}
                    </button>
                  </li>
                ))}
              </ol>
            </>
          )}
          {last.length > 0 && (
            <>
              <h2>{t("espace.flux.point.latest")}</h2>
              <ul>{last.map((n) => row(n, since(lang, n.updated, now)))}</ul>
            </>
          )}
        </div>
        {aside && (
          <div>
            {news.length > 0 && (
              <>
                <h2>{t("espace.flux.point.since", stamp(lang, left!, now))}</h2>
                <ul>{news.map((n) => row(n, n.done && Date.parse(n.done) > Date.parse(left!) ? t("espace.flux.point.done") : since(lang, n.updated, now)))}</ul>
              </>
            )}
            {works.length > 0 && (
              <>
                <h2>{t("espace.flux.point.works")}</h2>
                <ul>{works.map((n) => row(n, n.line))}</ul>
              </>
            )}
          </div>
        )}
      </div>
    </section>
  );
}
