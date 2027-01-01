/**
 * The fixtures every browser test uses.
 */

import { test as base, expect, request, type Page } from "@playwright/test";

import { started, type Server } from "./server";

interface Fixtures {
  server: Server;
  page: Page;
}

export const test = base.extend<Fixtures>({
  server: async ({}, use) => {
    await use(started());
  },

  page: async ({ page }, use) => {
    const faults: string[] = [];
    page.on("pageerror", (err) => faults.push(`uncaught: ${err.message}`));
    page.on("console", (msg) => {
      if (msg.type() === "error") faults.push(`console: ${msg.text()}`);
    });

    await use(page);

    expect(faults, "the page reported errors").toEqual([]);
  },
});

/** signIn opens a session the way a person does, through the form. */
export async function signIn(page: Page, server: Server, token = server.token) {
  await page.goto(server.url);
  await page.getByLabel("API token").fill(token);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Overview" })).toBeVisible();
}

/**
 * seed puts data in through the API rather than through the screen.
 */
export async function seed(
  server: Server,
  method: "POST" | "PUT" | "PATCH" | "DELETE",
  path: string,
  body?: unknown,
): Promise<Record<string, unknown>> {
  const context = await request.newContext({
    baseURL: server.url,
    extraHTTPHeaders: { Authorization: `Bearer ${server.token}` },
  });
  const response = await context.fetch(`/api/v1${path}`, { method, data: body });
  if (!response.ok()) {
    throw new Error(`seed ${method} ${path}: ${response.status()} ${await response.text()}`);
  }
  const text = await response.text();
  await context.dispose();
  return text ? (JSON.parse(text) as Record<string, unknown>) : {};
}

/**
 * meanwhile is somebody else changing a zone while a page has it open: one
 * TXT record, written through the API, which moves the zone's serial on.
 */
export async function meanwhile(server: Server, apex: string, name: string): Promise<void> {
  const context = await request.newContext({
    baseURL: server.url,
    extraHTTPHeaders: { Authorization: `Bearer ${server.token}` },
  });
  const listing = await context.get(`/api/v1/zones?name=${encodeURIComponent(apex)}`);
  const { items } = (await listing.json()) as { items: { id: string }[] };
  await context.dispose();
  if (!items[0]) throw new Error(`meanwhile: there is no zone ${apex}`);
  await seed(server, "POST", `/zones/${items[0].id}/records`, {
    name: `${name}.${apex}`,
    type: "TXT",
    data: '"written elsewhere"',
  });
}

/**
 * hold keeps back the first request to an address that matches, so that a later
 * one is answered before it. asked is when it was made, and release lets it
 * through and waits until the page has its answer.
 */
export async function hold(
  page: Page,
  address: RegExp,
): Promise<{ asked: Promise<void>; release: () => Promise<void> }> {
  let arrived = () => {};
  let letThrough = () => {};
  const asked = new Promise<void>((resolve) => (arrived = resolve));
  const released = new Promise<void>((resolve) => (letThrough = resolve));
  await page.route(
    address,
    async (route) => {
      arrived();
      await released;
      await route.continue();
    },
    { times: 1 },
  );
  return {
    asked,
    release: async () => {
      const answered = page.waitForResponse(address);
      letThrough();
      await (await answered).finished();
      // The page takes an answer in after the browser has it.
      await page.evaluate(() => new Promise((resolve) => setTimeout(resolve, 50)));
    },
  };
}

/**
 * reset empties the server of zones.
 *
 * Every spec file starts with one, because they share a server and run in file
 * order. Three things it does not clear, and each has caught a test out:
 *
 * - **The history.** A commit outlives the zone it describes, so that "who
 *   deleted example.com" survives the delete, and `/history` therefore lists
 *   every zone this server has ever had. An assertion about a commit names the
 *   zone it belongs to, or the next file to use the same zone name breaks it.
 * - **Where a serial ended.** A zone created again goes on from the serial it was
 *   deleted at, so what it starts with depends on the files that ran before.
 * - **The reverse zones another file's addresses fall into.** A file that
 *   creates a reverse zone picks up every address record inside it, including
 *   ones seeded for something else. Keep a file's addresses to a range it does
 *   not share.
 */
export async function reset(server: Server): Promise<void> {
  const context = await request.newContext({
    baseURL: server.url,
    extraHTTPHeaders: { Authorization: `Bearer ${server.token}` },
  });

  const listing = await context.fetch("/api/v1/zones?limit=1000");
  const page = (await listing.json()) as { items: { id: string }[] };
  for (const zone of page.items) {
    await context.fetch(`/api/v1/zones/${zone.id}`, { method: "DELETE" });
  }

  // The settings outlive the zones, and a file that leaves one changed decides
  // what the next file sees. Back to what a fresh server starts with.
  await context.fetch("/api/v1/settings", {
    method: "PATCH",
    data: { reverseConflictPolicy: "first-wins", transferAllow: [], notifyTargets: [] },
  });
  await context.dispose();
}

export { expect };
