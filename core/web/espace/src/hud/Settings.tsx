import { useState } from "react";
import { AnimatePresence, motion } from "motion/react";
import { Icon } from "../a2ui/icons";
import { putMode, type Mode } from "../data/api";
import { setMode, setGraphCentring, setGraphFiles, setGraphForces, step, store, useGraph } from "../data/store";
import { ForcesPanel } from "../graph/Forces";
import { useWords } from "../i18n";

// Settings are the workspace's own settings, under the corner's gear: its
// display, the graph or Flux (flux/Flux.tsx); with the graph, the
// graph's four forces and whether the open node becomes its centre
// (graph/Forces.tsx), whether it shows the nodes that carry a file
// (graph/files.ts, hidden by default), applied at once, the graph moving to them while the
// user sets them; eriphe-core keeps them with the view (keep.ts), for
// every screen. The rest of the settings are a link away (/settings).
// Narrow (a phone, the graph as a list), the gear is that link alone.

export function Settings({ narrow }: { narrow?: boolean }) {
  const { t } = useWords();
  const [open, setOpen] = useState(false);
  const forces = useGraph((s) => s.forces);
  const centring = useGraph((s) => s.centring);
  const files = useGraph((s) => s.files);
  const mode = useGraph((s) => s.mode);
  // The display changes at once, and back if eriphe-core could not keep it.
  const choose = (m: Mode) => {
    step(store, setMode, m);
    void putMode(m).catch(() => false).then((ok) => !ok && step(store, setMode, mode));
  };
  // On a phone the graph is a list: nothing of its forces to set, the gear
  // goes to the settings.
  if (narrow)
    return (
      <a className="hud-icon" href="/settings" aria-label={t("espace.settings")} title={t("espace.settings")}>
        <Icon name="settings" />
      </a>
    );
  return (
    <div className="hud-settings">
      <button
        type="button"
        className={`hud-icon${open ? " on" : ""}`}
        aria-expanded={open}
        aria-label={t("espace.settings")}
        title={t("espace.settings")}
        onClick={() => setOpen(!open)}
      >
        <Icon name="settings" />
      </button>
      <AnimatePresence>
        {open && (
          <motion.div
            className="hud-panel"
            role="region"
            aria-label={t("espace.settings")}
            initial={{ opacity: 0, y: -6 }}
            animate={{ opacity: 1, y: 0 }}
            exit={{ opacity: 0, y: -4 }}
            transition={{ duration: 0.2 }}
            onKeyDown={(e) => e.key === "Escape" && setOpen(false)}
          >
            <fieldset className="hud-mode">
              <legend>{t("espace.mode")}</legend>
              {(["graph", "flux"] as const).map((m) => (
                <label key={m}>
                  <input type="radio" name="espace-mode" checked={mode === m} onChange={() => choose(m)} />
                  <span>
                    <b>{t(`espace.mode.${m}`)}</b>
                    <small>{t(`espace.mode.${m}.why`)}</small>
                  </span>
                </label>
              ))}
            </fieldset>
            {mode === "graph" && <ForcesPanel value={forces} onChange={(f) => step(store, setGraphForces, f)} centred={centring} onCentred={(on) => step(store, setGraphCentring, on)} />}
            {mode === "graph" && <label className="forces-switch">
              <input type="checkbox" checked={files} onChange={(e) => step(store, setGraphFiles, e.target.checked)} />
              {t("espace.forces.file")}
            </label>}
            <a className="hud-more" href="/settings">
              {t("espace.settings.all")}
            </a>
          </motion.div>
        )}
      </AnimatePresence>
    </div>
  );
}
