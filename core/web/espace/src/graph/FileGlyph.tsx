import type { FileKind } from "../data/api";

// FileGlyph is the icon of what a file node's file is (files.ts), inside
// its small core: a PDF a page with its corner folded, an image a
// landscape, a video a play sign, an audio a wave, a text its lines. A few
// strokes on a 24 x 24 grid, hidden from assistive technology: the core's
// words say the kind.
const SHAPES: Record<FileKind, string[]> = {
  pdf: ["M6 3h8l4 4v14H6V3Z", "M14 3v4h4"],
  image: ["M4 5h16v14H4z", "m4 16 5-5 4 4 2-2 5 5"],
  video: ["M4 5h16v14H4z", "M10 9v6l5-3-5-3Z"],
  audio: ["M4 12h2", "M8 8v8", "M12 5v14", "M16 8v8", "M20 12h-2"],
  text: ["M5 6h14", "M5 10h14", "M5 14h14", "M5 18h9"],
};

export function FileGlyph({ kind }: { kind: FileKind }) {
  const shape = SHAPES[kind] ?? SHAPES.text;
  return (
    <svg className="gr-file-glyph" viewBox="0 0 24 24" aria-hidden="true" focusable="false">
      {shape.map((d) => (
        <path key={d} d={d} />
      ))}
    </svg>
  );
}
