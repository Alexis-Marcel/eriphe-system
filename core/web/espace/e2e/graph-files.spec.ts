import { expect, test } from "./fixtures";

// The nodes that carry a file in the graph (#831), against the test core
// of TestEspaceScenario (seeded at /e2e/files): hidden by default, the
// note that cites them alone; shown with the settings' switch, small and
// pale, an icon of their kind, linked to the note by a dashed line; the
// choice kept with the view, a reload shows them still.

test("the file nodes are hidden by default and shown with the settings' switch, kept", async ({ page, request }) => {
  const problems: string[] = [];
  page.on("console", (m) => m.type() === "error" && problems.push(`console: ${m.text()}`));
  page.on("pageerror", (e) => problems.push(`page: ${e.message}`));

  await page.goto("/espace");
  await expect(page.locator(".cs-bar input")).toBeVisible();
  const seeded = await request.post("/e2e/files");
  expect(seeded.ok(), await seeded.text()).toBe(true);
  const { note, video, pdf } = (await seeded.json()) as { note: string; video: string; pdf: string };
  await expect(page.locator('article.pg[aria-label="Reels et logement"]')).toBeVisible();
  await expect(page.locator(`.gr-node[data-node="${note}"]`)).toHaveCount(1);

  // Hidden: neither file has a bubble.
  const bubble = (id: string) => page.locator(`.gr-node[data-node="${id}"]`);
  await expect(bubble(video)).toHaveCount(0);
  await expect(bubble(pdf)).toHaveCount(0);

  // Shown: small and pale, an icon of their kind, their links dashed.
  const gear = page.locator('button[aria-label="Réglages"]');
  await gear.click();
  const toggle = page.getByLabel("Montrer chaque fichier");
  await expect(toggle).not.toBeChecked();
  const kept = page.waitForRequest((r) => r.method() === "PUT" && r.url().endsWith("/api/espace/view") && (r.postData() ?? "").includes('"fileNodes":true'));
  await toggle.check();
  await expect(bubble(video)).toHaveClass(/\bfile\b/);
  await expect(bubble(video)).toHaveAttribute("data-file", "video");
  await expect(bubble(pdf)).toHaveAttribute("data-file", "pdf");
  await expect(bubble(pdf).locator(".gr-file-glyph")).toHaveCount(1);
  await expect(bubble(pdf).locator("button.gr-core")).toHaveAttribute("aria-label", "Contrat de location, PDF");
  // (other specs' file nodes may be on the graph too: at least the note's two)
  await expect.poll(() => page.locator("line.gr-link[data-file]").count()).toBeGreaterThanOrEqual(2);

  // Kept with the view: after a reload, still shown.
  await kept;
  await page.reload();
  await expect(page.locator(".cs-bar input")).toBeVisible();
  await expect(bubble(pdf)).toHaveCount(1);
  await gear.click();
  await expect(toggle).toBeChecked();

  // Hidden again.
  await toggle.uncheck();
  await expect(bubble(video)).toHaveCount(0);
  await expect(bubble(pdf)).toHaveCount(0);

  expect(problems).toEqual([]);
});
