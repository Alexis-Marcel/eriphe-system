import type { Page } from "@playwright/test";
import { expect, test } from "./fixtures";

// Flux, the workspace's other display (src/flux/), against the test core of
// TestEspaceScenario: three subjects wait, their scenes made (/e2e/flux). It
// is chosen in the settings and left there; meanwhile the subjects come one
// at a time, and the user only talks. Its nodes stay on the test core's
// graph: named to play last, after the specs that measure where the bubbles
// are.

const scene = (page: Page) => page.locator(".fx-scene");
const line = (page: Page) => page.locator(".fx-line");
const say = async (page: Page, text: string) => {
  const input = page.locator(".cs-bar input:not([type=file])");
  await input.fill(text);
  await input.press("Enter");
};
const errors = (page: Page) => {
  const out: string[] = [];
  page.on("console", (m) => m.type() === "error" && out.push(`console: ${m.text()}`));
  page.on("pageerror", (e) => out.push(`page: ${e.message}`));
  return out;
};
const choose = async (page: Page, name: "Graphe" | "Flux") => {
  await page.getByRole("button", { name: "Réglages" }).click();
  const kept = page.waitForResponse((r) => r.url().endsWith("/api/espace/mode"));
  await page.getByRole("radio", { name: new RegExp(`^${name}`) }).check();
  expect((await kept).status()).toBe(204);
  await page.getByRole("button", { name: "Réglages" }).click();
};
const shot = async (page: Page, name: string) => {
  if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/${name}.png` });
};

test.afterEach(async ({ request }) => {
  expect((await request.post("/e2e/flux/end")).ok()).toBe(true);
});

test("flux: subjects come one at a time, the user only talks, and the graph is a click away", async ({ page, request }) => {
  const problems = errors(page);
  expect((await request.post("/e2e/flux")).ok()).toBe(true);
  await page.goto("/espace");
  await expect(page.locator(".gr-viewport")).toBeVisible(); // the graph, until the user chooses
  await choose(page, "Flux");
  await expect(page.locator(".gr-viewport")).toHaveCount(0);

  // The heaviest comes by itself: its scene shows, Eriphe says what it wants.
  await expect(scene(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  await expect(scene(page)).toContainText("2 400 €");
  await expect(line(page)).toContainText("Dis-moi si je l'envoie à Sam.");
  await expect(page.locator(".fx-count")).toHaveText("3 t'attendent");
  await expect(scene(page).getByRole("button")).toHaveCount(0);
  await shot(page, "scene");

  // It stays, reloaded too.
  await page.reload();
  await expect(scene(page)).toHaveAttribute("aria-label", "Devis pour Nova");

  // A question keeps it: Eriphe's answer is whole over the bar.
  await say(page, "Pourquoi ce prix ?");
  const answer = line(page).locator(".orb-answer"), orb = line(page).getByRole("button", { name: "Revoir la dernière réponse" });
  await expect(answer).toContainText("une dernière phrase, tout au bout.");
  await expect(scene(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  const [a, b] = [(await scene(page).boundingBox())!, (await line(page).boundingBox())!];
  expect(a.y + a.height).toBeLessThanOrEqual(b.y);
  await shot(page, "answer");
  // A click on the scene puts it away, the orb brings it back.
  await scene(page).getByRole("heading").first().click();
  await expect(line(page)).toContainText("Dis-moi si je l'envoie à Sam.");
  await orb.click();
  await expect(answer).toContainText("une dernière phrase, tout au bout.");

  // Settled, the next is there, and Eriphe's answer says what it wants.
  await say(page, "Envoie-le");
  await expect(scene(page)).toHaveAttribute("aria-label", "Titre de l'article");
  await expect(line(page)).toContainText("C'est parti. Dis-moi quelle version je garde.");
  await expect(page.locator(".fx-count")).toHaveText("2 t'attendent");

  // What is around it; a note opens over the scene, and closing it comes back.
  const near = page.locator(".fx-near");
  await expect(near).toContainText("Écriture");
  await near.getByRole("button", { name: "Sources de l'article" }).click();
  const note = page.locator(".fx-card article.pg");
  await expect(note).toHaveAttribute("aria-label", "Sources de l'article");
  await note.getByRole("button", { name: "Fermer cette page" }).click();
  await expect(scene(page)).toHaveAttribute("aria-label", "Titre de l'article");
  // So does one Eriphe shows, and one the scene names.
  await say(page, "Ouvre mes sources.");
  await expect(note).toHaveAttribute("aria-label", "Sources de l'article");
  await note.getByRole("button", { name: "Fermer cette page" }).click();
  await scene(page).getByText("Sources de l'article").click();
  await expect(note).toBeVisible();
  await note.getByRole("button", { name: "Fermer cette page" }).click();

  // Put off, it comes after the rest, never by itself.
  await say(page, "Plus tard.");
  await expect(scene(page)).toHaveAttribute("aria-label", "Voyage à Lisbonne");
  await expect(line(page)).toContainText("Je le garde. Dis-moi lequel je prends.");
  await say(page, "C'est bon pour moi.");
  await expect(line(page)).toContainText("Plus rien ne t'attend.");
  await expect(page.locator(".fx-point")).toContainText("Un sujet t'attend.");
  await page.waitForTimeout(3000);
  await expect(scene(page)).toHaveCount(0);

  // The overview brings it back on request, and is there on request.
  await page.locator(".fx-point").getByRole("button", { name: "Titre de l'article" }).click();
  await expect(scene(page)).toHaveAttribute("aria-label", "Titre de l'article");
  await page.locator(".fx-count").click();
  await expect(page.locator(".fx-point")).toBeVisible();
  await shot(page, "overview");
  await page.locator(".fx-count").click();
  await expect(scene(page)).toHaveAttribute("aria-label", "Titre de l'article");

  await choose(page, "Graphe");
  await expect(page.locator(".gr-viewport")).toBeVisible();
  expect(problems).toEqual([]);
});

test("flux: what is urgent speaks, and never takes the place of what is read", async ({ page, request }) => {
  const problems = errors(page);
  await request.post("/e2e/flux");
  await page.goto("/espace");
  await choose(page, "Flux");
  await expect(scene(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  expect((await request.post("/e2e/flux/urgent")).ok()).toBe(true);
  await expect(page.locator(".fx-hot")).toContainText("Le site ne répond plus.");
  await shot(page, "urgent");
  await page.waitForTimeout(2600);
  await expect(scene(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  await say(page, "Montre l'urgence.");
  await expect(scene(page)).toHaveAttribute("aria-label", "Le site ne répond plus.");
  await expect(page.locator(".fx-hot")).toHaveCount(0);
  await say(page, "C'est bon pour moi.");
  await expect(scene(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  expect(problems).toEqual([]);
});

test("flux: nothing comes while the user writes", async ({ page, request }) => {
  await page.goto("/espace");
  await choose(page, "Flux");
  const input = page.locator(".cs-bar input:not([type=file])");
  await input.fill("Je pensais à");
  await request.post("/e2e/flux");
  await page.waitForTimeout(3000);
  await expect(scene(page)).toHaveCount(0);
  await input.fill("");
  await expect(scene(page)).toHaveAttribute("aria-label", "Devis pour Nova");
});

test("flux: a message says which subject was on the screen", async ({ page, request }) => {
  await request.post("/e2e/flux");
  await page.goto("/espace");
  await choose(page, "Flux");
  await expect(scene(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  const sent = page.waitForRequest((r) => r.url().endsWith("/messages") && r.method() === "POST");
  await say(page, "Pourquoi ce prix ?");
  expect(new URLSearchParams((await sent).postData() ?? "").get("subject")).toMatch(/^\d+$/);
});

test("flux: on a phone, the same scenes", async ({ page, request }) => {
  const problems = errors(page);
  await request.post("/e2e/flux");
  await page.goto("/espace");
  await choose(page, "Flux");
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(scene(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  const box = (await scene(page).boundingBox())!;
  expect(box.x).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width).toBeLessThanOrEqual(390);
  await shot(page, "phone");
  await say(page, "C'est bon pour moi.");
  await expect(scene(page)).toHaveAttribute("aria-label", "Titre de l'article");
  expect(problems).toEqual([]);
});

test("flux: back from an absence, what moved first, and nothing comes before the user says so", async ({ page, request }) => {
  const problems = errors(page);
  await request.post("/e2e/flux");
  await page.goto("/espace");
  await choose(page, "Flux");
  await expect(scene(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  // The core says they left two hours ago, until they saw it.
  let left = new Date(Date.now() - 2 * 3600_000).toISOString();
  await page.route("**/api/espace/back", async (route) => {
    if (route.request().method() === "PUT") {
      left = "";
      return route.fulfill({ status: 204 });
    }
    return route.fulfill({ json: left ? { left } : {} });
  });
  await page.reload();
  const point = page.locator(".fx-point");
  await expect(point).toContainText("Depuis ton départ");
  await expect(point).toContainText("Sources de l'article"); // written meanwhile
  await expect(line(page)).toContainText("Te revoilà.");
  await page.waitForTimeout(2600);
  await expect(scene(page)).toHaveCount(0);
  await point.getByRole("button", { name: "Devis pour Nova" }).click();
  await expect(scene(page)).toHaveAttribute("aria-label", "Devis pour Nova");
  await expect.poll(() => left).toBe("");
  expect(problems).toEqual([]);
});
