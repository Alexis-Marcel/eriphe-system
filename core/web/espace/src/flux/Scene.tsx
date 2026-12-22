import { useMemo } from "react";
import type { Wiki } from "../a2ui/markdown";
import type { SubjectFront } from "../data/api";
import { useWords } from "../i18n";
import { PageBody } from "../page/Body";
import { Card } from "../page/Card";

// Scene is the subject in front, as the composer drew it (scenes.go): it
// shows, and holds nothing to press. What waits for the user's yes is shown
// as eriphe-core holds it, never in the composer's words, and answered in
// words (talk.go). A link of its text opens the note beside it.
export function Scene({ x, onOpen }: { x: SubjectFront; onOpen: (id: string) => void }) {
  const { t } = useWords();
  const wiki = useMemo<Wiki>(
    () => ({
      find: (name) => {
        const r = x.refs?.[name];
        return r && { id: r.id, title: r.title || t("espace.external"), named: true, archived: r.archived, file: r.file };
      },
      open: (id) => onOpen(id),
      none: t("espace.wiki.none"),
      archived: (title) => t("espace.wiki.archived", title),
    }),
    [x.refs, onOpen, t],
  );
  return (
    <article className="fx-scene" aria-label={x.title}>
      <h1>{x.title}</h1>
      <PageBody body={x.body} wiki={wiki} />
      {!!x.cards?.length && (
        <div className="fx-held">
          {x.cards.map((ref) => (
            <Card key={ref} refText={ref} surface="scene" shown />
          ))}
        </div>
      )}
      {x.approve && (
        <p className="fx-approve">
          <a href={x.approve}>{t("espace.flux.approve")}</a>
        </p>
      )}
    </article>
  );
}
