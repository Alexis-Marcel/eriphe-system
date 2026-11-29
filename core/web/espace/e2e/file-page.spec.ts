import { expect, test } from "./fixtures";

// A file node's page (#828), against the test core of TestEspaceScenario
// (seeded at /e2e/files): a note embeds a video (![[Reel du lundi]]),
// shown compact, a player and its name; eriphe-core serves the video by
// ranges, signed, in a sandbox; its name opens the video's own page. The
// note's link [[Contrat de location#page=7]] opens the contract's page at
// its seventh page, drawn by the bundled pdf.js; its versions list the
// draft it replaced, which shows the file it carried then.

test("a page embedding a video shows its player and opens its page; a link opens a PDF at its page", async ({ page, request }) => {
  const problems: string[] = [];
  page.on("console", (m) => m.type() === "error" && problems.push(`console: ${m.text()}`));
  page.on("pageerror", (e) => problems.push(`page: ${e.message}`));

  await page.goto("/espace");
  await expect(page.locator(".cs-bar input")).toBeVisible();
  const seeded = await request.post("/e2e/files");
  expect(seeded.ok(), await seeded.text()).toBe(true);
  const { video, pdf } = (await seeded.json()) as { note: string; video: string; pdf: string };
  const note = page.locator('article.pg[aria-label="Reels et logement"]');
  await expect(note).toBeVisible();

  // The compact player, and its name.
  const player = note.locator(".md-embed-video video");
  await expect(player).toHaveAttribute("controls", "");
  const src = (await player.getAttribute("src"))!;
  expect(src.startsWith(`/espace/files/${video}?s=`)).toBe(true);
  await expect(note.locator(".md-embed-video small")).toHaveText("MP4 · 64 Ko");

  // Served by ranges, signed, never run in the workspace's origin.
  const part = await page.request.get(src, { headers: { Range: "bytes=4-11" } });
  expect(part.status()).toBe(206);
  expect((await part.body()).toString("latin1")).toBe("ftypmp42");
  expect(part.headers()["content-range"]).toMatch(/^bytes 4-11\/\d+$/);
  expect(part.headers()["content-security-policy"]).toBe("default-src 'none'; sandbox");
  expect(part.headers()["x-content-type-options"]).toBe("nosniff");
  expect((await page.request.get(`/espace/files/${video}?s=forged`)).status()).toBe(403);

  // Its name opens the video's page: the video first, large.
  await note.locator(".md-embed-video .md-embed-name").click();
  const reel = page.locator('article.pg[aria-label="Reel du lundi"]');
  await expect(reel.locator('.pg-file-stage[data-kind="video"] video.pg-video')).toHaveAttribute("src", src);
  await expect(reel.locator(".pg-desc")).toHaveText("Un Reel sur le budget, 42 s.");
  await expect(reel.locator(".pg-cited .a2-wiki")).toHaveText(["Reels et logement"]);

  // The note's link to the contract's seventh page opens it there.
  await note.locator(`button.a2-wiki[data-node="${pdf}"]`).click();
  const contract = page.locator('article.pg[aria-label="Contrat de location"]');
  const fig = contract.locator("figure.pg-pdf");
  await expect(fig).toHaveAttribute("data-state", "shown");
  await expect(fig.locator("canvas.pg-pdf-page")).toHaveCount(8);
  await expect(fig).toHaveAttribute("data-page", "7");
  await expect(contract.locator(".pg-pnav-at")).toHaveText("page 7 / 8");
  await expect(fig.locator('canvas[data-page="7"]')).toHaveAttribute("data-drawn", "1");
  // the seventh page is at the top of the page's body, under the page
  // bar, which stays in view
  const at = await contract.evaluate((pg) => {
    const body = pg.querySelector(".pg-body")!.getBoundingClientRect();
    const bar = pg.querySelector(".pg-pnav")!.getBoundingClientRect();
    const c = pg.querySelector('canvas[data-page="7"]')!.getBoundingClientRect();
    return { bar: bar.top - body.top, page: c.top - bar.bottom };
  });
  expect(at.bar).toBeGreaterThanOrEqual(-1);
  expect(at.bar).toBeLessThan(40);
  expect(at.page).toBeGreaterThanOrEqual(0);
  expect(at.page).toBeLessThan(40);

  // Its versions: the signed contract, and the draft it replaced, which
  // shows the file it carried then.
  const versions = contract.locator(".pg-fversions button");
  await expect(versions).toHaveCount(2);
  await expect(versions.first()).toHaveAttribute("aria-current", "true");
  await versions.last().click();
  await expect(contract.locator(".pg-old")).toBeVisible();
  await expect(fig).toHaveAttribute("data-state", "shown");
  await expect(fig.locator("canvas.pg-pdf-page")).toHaveCount(1);
  await expect(contract.locator(".pg-fversions button").last()).toHaveAttribute("aria-current", "true");

  // Closed and opened again from its bubble (the files shown: hidden, a
  // file node is on the graph only while its page is open), it starts at
  // its first page: the link's anchor was spent.
  await contract.locator(".pg-x").click();
  await expect(contract).toHaveCount(0);
  await expect(page.locator(`.gr-node[data-node="${pdf}"]`)).toHaveCount(0);
  await page.locator('button[aria-label="Réglages"]').click();
  await page.getByLabel("Montrer chaque fichier").check();
  await page.locator('button[aria-label="Réglages"]').click();
  // (by the keyboard: with the other specs' files shown, its bubble may be
  // out of the camera, which frames the page open)
  await page.locator(`.gr-node[data-node="${pdf}"] .gr-core`).press("Enter");
  await expect(fig).toHaveAttribute("data-state", "shown");
  await expect(fig.locator("canvas.pg-pdf-page")).toHaveCount(8);
  await expect(fig).toHaveAttribute("data-page", "1");

  expect(problems).toEqual([]);
});
