import { since, stamp } from "../a2ui/format";
import { useNow } from "../a2ui/now";
import type { GraphNode } from "../data/api";
import { useGraph } from "../data/store";
import { titleOf } from "../graph/model";
import { useWords } from "../i18n";
import { glances, latest, moved, queue, running } from "./model";

// Overview is where things stand, when no subject is in front or when the
// user asks: what waits for them, in the order it will come and why; what
// Eriphe works on; what is only there to see. With nothing waiting, the
// subjects that moved last, to go on with one. Back from an absence (left),
// what changed meanwhile too.
const LATEST = 5;

export function Overview({ left, onOpen }: { left?: string; onOpen: (id: string) => void }) {
  const { t, lang } = useWords();
  const nodes = useGraph((s) => s.nodes);
  const now = useNow();
  const yours = queue(nodes), seen = glances(nodes), works = running(nodes), news = left ? moved(nodes, left, LATEST) : [];
  const row = (n: GraphNode, says?: string) => (
    <li key={n.id}>
      <button type="button" onClick={() => onOpen(n.id)}>
        <b>{titleOf(n, t("espace.external"))}</b>
        {says && <span>{says}</span>}
      </button>
    </li>
  );
  const aside = news.length > 0 || works.length > 0 || seen.length > 0;
  return (
    <section className="fx-point" aria-label={t("espace.flux.point")}>
      <h1>{yours.length === 0 ? t("espace.flux.point.none") : yours.length === 1 ? t("espace.flux.point.one") : t("espace.flux.point.many", yours.length)}</h1>
      <div className={aside ? "fx-cols" : "fx-cols one"}>
        <div>
          {yours.length > 0 ? (
            <>
              <h2>{t("espace.flux.point.order")}</h2>
              <ol>{yours.map((n) => row(n, n.attention!.later ? t("espace.flux.later", n.attention!.why) : n.attention!.why))}</ol>
            </>
          ) : (
            latest(nodes, LATEST).length > 0 && (
              <>
                <h2>{t("espace.flux.point.latest")}</h2>
                <ul>{latest(nodes, LATEST).map((n) => row(n, since(lang, n.updated, now)))}</ul>
              </>
            )
          )}
        </div>
        {aside && (
          <div>
            {news.length > 0 && (
              <>
                <h2>{t("espace.flux.point.since", stamp(lang, left, now))}</h2>
                <ul>{news.map((n) => row(n, n.done && Date.parse(n.done) > Date.parse(left!) ? t("espace.flux.point.done") : since(lang, n.updated, now)))}</ul>
              </>
            )}
            {works.length > 0 && (
              <>
                <h2>{t("espace.flux.point.works")}</h2>
                <ul>{works.map((n) => row(n, n.line))}</ul>
              </>
            )}
            {seen.length > 0 && (
              <>
                <h2>{t("espace.flux.point.glances")}</h2>
                <ul>{seen.map((n) => row(n, n.attention?.why ?? t("espace.flux.point.result")))}</ul>
              </>
            )}
          </div>
        )}
      </div>
    </section>
  );
}
