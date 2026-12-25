/**
 * The cluster page, on the server the browser tests run, which is a single
 * one: its configuration has no cluster section. That is a way to run rather
 * than a fault, and the page says what it would take to change it.
 *
 * A cluster cannot be made of that one server without changing it for every
 * file that shares it, so the tests of a member stand in for the API's answers
 * about the cluster. What they check is what the page does with those answers,
 * and what it sends.
 */

import type { Page } from "@playwright/test";

import { expect, signIn, test } from "./fixtures";

test("a single server says what a cluster would take", async ({ page, server }) => {
  await signIn(page, server);
  await page.getByRole("link", { name: "Cluster", exact: true }).click();

  await expect(page).toHaveURL(/\/cluster$/);
  await expect(page.getByRole("heading", { name: "A single server" })).toBeVisible();
  await expect(page.getByText(/has no cluster section/)).toBeVisible();
  await expect(page.getByText("openssl rand -base64 32", { exact: false })).toBeVisible();
  // Nothing to start on a server that has no address for the others to reach.
  await expect(page.getByRole("button", { name: "Start a cluster" })).toHaveCount(0);
});

/**
 * asMember answers for the cluster as ns1 would, leading ns2 and ns3, and a
 * witness beside them where asked to. ns2 runs an older version, and once
 * opts.late.now is set it hears from ns1 late and answers slower. opts.log is
 * how far ns1 has got, applied and committed, where that is not 12 of 12.
 */
async function asMember(
  page: Page,
  opts: { removed?: boolean; witness?: boolean; late?: { now: boolean }; log?: [number, number] } = {},
) {
  const at = (applied: number, more: object = {}) => ({ applied, committed: 12, removed: false, ...more });
  const members = () =>
    [
      {
        id: "ns1",
        address: "192.0.2.1:8054",
        role: "voter",
        leader: !opts.removed,
        progress: at(12, { version: "0.13.0" }),
      },
      {
        id: "ns2",
        address: "192.0.2.2:8054",
        role: "voter",
        leader: false,
        answerMs: opts.late?.now ? 4 : 0,
        progress: at(9, { version: "0.12.0", leaderContactMs: opts.late?.now ? 640 : 40 }),
      },
      {
        id: "ns3",
        address: "192.0.2.3:8054",
        role: "voter",
        leader: false,
        trouble: "not reached: connection refused",
      },
      {
        id: "w1",
        address: "192.0.2.9:8054",
        role: "witness",
        leader: false,
        answerMs: 2,
        progress: at(12, { version: "0.3.0" }),
      },
    ].filter((m) => !(opts.removed && m.id === "ns1") && (opts.witness || m.id !== "w1"));
  const removed: string[] = [];

  await page.route("**/api/v1/cluster", (route) =>
    route.fulfill({
      json: {
        self: { id: "ns1", address: "192.0.2.1:8054" },
        replicating: true,
        removed: Boolean(opts.removed),
        applied: opts.log?.[0] ?? 12,
        committed: opts.log?.[1] ?? 12,
        version: "0.13.0",
        members: members().filter((m) => !removed.includes(m.id)),
        quorum: opts.removed
          ? undefined
          : opts.witness
            ? { voters: 4, needed: 3, answered: 3 }
            : { voters: 3, needed: 2, answered: 2 },
      },
    }),
  );
  await page.route("**/api/v1/cluster/members/*", (route) => {
    removed.push(new URL(route.request().url()).pathname.split("/").pop() ?? "");
    return route.fulfill({ status: 204 });
  });
  return removed;
}

// A log grows with every write, so the plate says whether this server is
// current or how far behind it is, and leaves the long numbers to the pointer.
test("this server's log reads as current or behind, not as two long numbers", async ({ page, server }) => {
  await asMember(page, { log: [1234560, 1234567] });
  await signIn(page, server);
  await page.getByRole("link", { name: "Cluster", exact: true }).click();

  const plate = page.getByRole("region", { name: "This server" });
  await expect(plate.getByText("7 entries behind")).toHaveAttribute("title", /applied 1,234,560 of 1,234,567/);
  await expect(plate).not.toContainText("1234567");
  await expect(plate).not.toContainText("1,234,567");
});

// D47: how far each member has got, as it said when the page asked.
test("each member says how far it has got", async ({ page, server }) => {
  await asMember(page);
  await signIn(page, server);
  await page.getByRole("link", { name: "Cluster", exact: true }).click();

  await expect(page.getByRole("row", { name: /ns1/ })).toContainText("Current");
  await expect(page.getByRole("row", { name: /ns2/ })).toContainText("3 entries behind");
  await expect(page.getByRole("row", { name: /ns3/ })).toContainText("Not reached");
  // Why, under it rather than in a tooltip, and the answer above everything.
  await expect(page.getByRole("row", { name: /ns3/ })).toContainText("connection refused");
  await expect(page.getByText("One failure from stopping", { exact: true })).toBeVisible();
});

// D61: the version each member runs, and how closely it follows the leader.
test("each member says its version and how closely it follows", async ({ page, server }) => {
  const late = { now: false };
  await asMember(page, { witness: true, late });
  await signIn(page, server);
  await page.getByRole("link", { name: "Cluster", exact: true }).click();

  const row = (id: string) => page.getByRole("row", { name: new RegExp(id) });
  await expect(page.getByLabel("This server")).toContainText("0.13.0");
  await expect(row("ns1")).toContainText("0.13.0");
  // An older version is marked; the witness counts its own, and is not.
  await expect(row("ns2").getByText("0.12.0")).toHaveAttribute("title", "Not the version this server runs, 0.13.0");
  await expect(row("w1").getByTitle(/Not the version/)).toHaveCount(0);

  await expect(row("ns2")).toContainText("40 ms");
  await expect(row("ns2")).toContainText("answered in under 1 ms");
  await expect(row("ns1")).not.toContainText(" ms");
  // The leader has nobody to hear from, and says so; one that did not answer does not.
  await expect(row("ns1").getByText("Is the leader")).toHaveAttribute("title", "The leader has nobody to hear from");
  await expect(row("ns3")).not.toContainText("answered");
  await expect(row("ns3")).not.toContainText("Is the leader");

  // Asked again, the page draws what it was told, and a late leader reads late.
  await expect(row("ns2").getByLabel(/Leader contact of ns2/)).toHaveCount(0);
  late.now = true;
  await page.getByRole("button", { name: "Refresh" }).click();
  await expect(row("ns2")).toContainText("640 ms");
  await expect(row("ns2").getByText("640 ms")).toHaveClass(/text-warn/);
  await expect(row("ns2")).toContainText("answered in 4 ms");
  await expect(row("ns2").getByLabel("Leader contact of ns2 over the last five minutes")).toBeVisible();
});

test("a member is taken out of the cluster from its row", async ({ page, server }) => {
  const removed = await asMember(page);
  await signIn(page, server);
  await page.getByRole("link", { name: "Cluster", exact: true }).click();

  await page.getByRole("button", { name: "Remove ns2" }).click();
  const dialog = page.getByRole("dialog");
  // ns3 is off, so taking out ns2, which answers, leaves no majority.
  await expect(dialog.getByText("The cluster would stop taking writes")).toBeVisible();
  await dialog.getByRole("button", { name: "Remove it" }).click();

  await expect(dialog).toBeHidden();
  expect(removed).toEqual(["ns2"]);
  await expect(page.getByRole("row", { name: /ns2/ })).toHaveCount(0);

  // On its own row the same act is leaving.
  await page.getByRole("button", { name: "Leave the cluster" }).click();
  await expect(page.getByRole("dialog").getByRole("button", { name: "Leave" })).toBeVisible();
});

test("a server taken out of its cluster says so", async ({ page, server }) => {
  await asMember(page, { removed: true });
  await signIn(page, server);
  await page.getByRole("link", { name: "Cluster", exact: true }).click();

  await expect(page.getByText("This server has left its cluster")).toBeVisible();
  await expect(page.getByText(/discard its Raft\s+directory only/)).toBeVisible();
  await expect(page.getByText("as this server last knew them", { exact: false })).toBeVisible();
  await expect(page.getByRole("button", { name: /^Remove / })).toHaveCount(0);
});

// Joining happens on the other server, so the page says what to write there.
test("adding a server says what to write on it", async ({ page, server }) => {
  await asMember(page);
  await signIn(page, server);
  await page.getByRole("link", { name: "Cluster", exact: true }).click();

  await page.getByRole("button", { name: "Add a server" }).click();
  const dialog = page.getByRole("dialog", { name: "Add a server" });
  await expect(dialog.getByText("weg serve --join 192.0.2.1:8054")).toBeVisible();
  await expect(dialog.getByText("wegwitness serve --join 192.0.2.1:8054")).toBeVisible();
});

// A cluster without a majority takes no writes, and every page says so rather
// than offering a change and refusing it once it is filled in.
test("without a majority, no page offers a change", async ({ page, server }) => {
  await page.route("**/api/v1/cluster", (route) =>
    route.fulfill({
      json: {
        self: { id: "ns1", address: "192.0.2.1:8054" },
        replicating: true,
        removed: false,
        applied: 12,
        committed: 12,
        members: [
          { id: "ns1", address: "192.0.2.1:8054", role: "voter", leader: false },
          { id: "ns2", address: "192.0.2.2:8054", role: "voter", leader: false },
          { id: "ns3", address: "192.0.2.3:8054", role: "voter", leader: false },
        ],
        quorum: { voters: 3, needed: 2, answered: 1 },
      },
    }),
  );
  await signIn(page, server);
  await page.getByRole("link", { name: "Zones" }).click();

  await expect(page.getByRole("status").getByText("No writes", { exact: true })).toBeVisible();
  await expect(page.getByText(/The cluster takes no writes: 1 of 3 voters answered/)).toBeVisible();
  await expect(page.getByRole("button", { name: "+ New zone" })).toHaveCount(0);
  await expect(page.getByRole("link", { name: "takes no writes" })).toBeVisible();
});
