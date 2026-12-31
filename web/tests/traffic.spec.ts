/**
 * Who asks, and for what (D62), and who calls the API (D63).
 */

import { createSocket } from "node:dgram";

import { late, share, whoAround } from "#lib/traffic.ts";
import type { TopQueries } from "#lib/traffic.ts";
import type { TopRequests } from "#lib/api/index.ts";

import { expect, signIn, test } from "./fixtures";
import { started } from "./server";

const now = new Date("2026-12-25T12:00:00Z");
const back = (minutes: number) => new Date(now.getTime() - minutes * 60e3);

test("a finding leads to the shortest list that reaches it, and to none past a day", () => {
  const to = (signal: string, minutes: number) => whoAround(signal, back(minutes), now)?.href;
  expect(to("dns.queries", 5)).toBe("/traffic?range=15m");
  expect(to("dns.queries", 40)).toBe("/traffic?range=1h");
  expect(to("dns.queries", 600)).toBe("/traffic?range=24h");
  expect(to("dns.queries", 25 * 60)).toBeUndefined();
  expect(to("api.blocked", 5)).toBe("/traffic/api?range=15m");
  expect(to("write.oldest", 5)).toBe("/traffic/api?range=15m");
  expect(to("write.disk", 5)).toBeUndefined();
  expect(to("storage.free_share", 5)).toBeUndefined();
});

test("a share that is there never reads as none", () => {
  expect([share(1, 1_000_000), share(5, 100), share(74, 100), share(0, 0)]).toEqual(["<0.1%", "5.0%", "74%", "0%"]);
});

const lists: TopQueries = {
  range: "1h",
  from: back(63).toISOString(),
  to: now.toISOString(),
  total: 100_000,
  estimated: true,
  outcomes: [{ value: "NXDOMAIN", count: 90_000 }],
  clients: Array.from({ length: 10 }, (_, i) => ({ value: `198.51.100.${i}`, count: 100 })),
  zones: [
    { zone: "example.com.", count: 90_000 },
    { zone: null, count: 10_000 },
  ],
  names: [{ value: "www.example.com.", count: 2000 }],
  flows: [{ client: "198.51.100.0", zone: "example.com.", type: "A", outcome: "NXDOMAIN", count: 100 }],
  members: [
    { member: "ns1", total: 60_000, from: back(63).toISOString() },
    { member: "ns2", total: 40_000, from: back(20).toISOString() },
    { member: "ns3", total: 0, trouble: "not reached: connection refused" },
  ],
};

test("a member that started within the range is late, one that did not answer is not", () => {
  expect(late(lists).map((l) => l.member)).toEqual(["ns2"]);
});

test("the page says who is missing, what is estimated, and that nobody stands out", async ({ page, server }) => {
  await page.route("**/api/v1/queries/top?**", (route) => route.fulfill({ json: lists }));
  await signIn(page, server);
  await page.goto(`${server.url}/traffic`);

  await expect(page.getByText("ns3: not reached: connection refused")).toBeVisible();
  await expect(page.getByText(/estimated from a share/)).toBeVisible();
  await expect(page.getByText(/they begin at .* on ns2\./)).toBeVisible();
  const clients = page.getByRole("region", { name: "Clients" });
  await expect(clients.getByText(/Nobody stands out: together they sent 1.0%/)).toBeVisible();
  const zones = page.getByRole("region", { name: "Zones" });
  await expect(zones.getByRole("listitem").filter({ hasText: "No zone here" })).toContainText("10%");
});

test("a query is in the lists, and leads to the stream narrowed to it", async ({ page, server }) => {
  const { dns } = started();
  const at = dns.lastIndexOf(":");
  const socket = createSocket("udp4");
  const labels = ["who", "asks", "invalid"].map((l) => Buffer.concat([Buffer.from([l.length]), Buffer.from(l)]));
  const query = Buffer.concat([
    Buffer.from([1, 2, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0]),
    ...labels,
    Buffer.from([0, 0, 1, 0, 1]),
  ]);
  // Not once: after the flood of the stream's tests the lists may be estimated,
  // and those leave out what was asked for next to never.
  for (let i = 0; i < 50; i++) {
    await new Promise((sent) => socket.send(query, Number(dns.slice(at + 1)), dns.slice(0, at), sent));
  }
  socket.close();
  // Counted within a second, and the page is read again only every ten.
  await new Promise((resolve) => setTimeout(resolve, 1500));

  await signIn(page, server);
  await page.keyboard.press("g");
  await page.keyboard.press("f");
  await expect(page).toHaveURL(/\/traffic$/);
  await page.getByRole("button", { name: "15m" }).click();
  await expect(page).toHaveURL(/range=15m/);

  await expect(page.getByRole("link", { name: "who.asks.invalid." })).toBeVisible();
  await page.getByRole("region", { name: "Who asks what" }).getByRole("link", { name: "127.0.0.1" }).first().click();
  await expect(page).toHaveURL(/\/stream\?client=127\.0\.0\.1/);
  await expect(page.getByLabel("Watch one address or network")).toHaveValue("127.0.0.1");
});

const calls: TopRequests = {
  range: "1h",
  from: back(63).toISOString(),
  to: now.toISOString(),
  total: 2200,
  refused: 210,
  failed: 1,
  rejected: 11,
  blocked: 199,
  routes: [
    { method: "GET", path: "/metrics", count: 1800, refused: 0, failed: 0, timed: 1800, meanMs: 2.4, slowestMs: 31 },
    { method: "GET", path: "/zones/{zoneId}/records", count: 397, refused: 0, failed: 0, timed: 397, meanMs: 12.4, slowestMs: 4210 },
    { method: "GET", path: "/queries/stream", count: 3, refused: 0, failed: 0, timed: 0, meanMs: 0, slowestMs: 0 },
  ],
  callers: [
    { name: "bootstrap", via: "interface", count: 1700, refused: 0, failed: 0 },
    { name: null, via: "other", count: 210, refused: 210, failed: 0 },
  ],
  slowest: [
    { at: back(4).toISOString(), member: "ns2", method: "POST", path: "/zones/import", caller: "ci", via: "weg", status: 201, ms: 4210, spent: { queueMs: 3900, logMs: 14, workMs: 296 } },
    { at: back(5).toISOString(), member: "ns1", method: "PUT", path: "/zones/{zoneId}/rrsets", caller: "external-dns", via: "other", status: 200, ms: 214.7, spent: { queueMs: 2, logMs: 210.4, workMs: 2.3 } },
  ],
  failures: [
    { at: back(2).toISOString(), member: "ns1", method: "PATCH", path: "/records/{recordId}", caller: "ci", via: "other", status: 503, ms: 12 },
  ],
  addresses: [{ address: "198.51.100.66", rejected: 11, blocked: 199, last: back(1).toISOString() }],
  members: [
    { member: "ns1", total: 1200, from: back(63).toISOString() },
    { member: "ns2", total: 1000, from: back(63).toISOString() },
    { member: "ns3", total: 0, trouble: "not reached: connection refused" },
  ],
};

test("the API's page says what is slow, what failed and who fails to sign in", async ({ page, server }) => {
  await page.route("**/api/v1/requests/top?**", (route) => route.fulfill({ json: calls }));
  await signIn(page, server);
  await page.goto(`${server.url}/traffic/api`);

  await expect(page.getByText("ns3: not reached: connection refused")).toBeVisible();
  await expect(page.getByText("2,200 requests to every server together, 210 refused and 1 failed.")).toBeVisible();
  const row = (region: string, text: string) =>
    page.getByRole("region", { name: region }).getByRole("row").filter({ hasText: text });
  await expect(row("Routes", "/metrics")).toContainText("2.4 ms");
  // A stream lasts as long as somebody watches, which says nothing about the server.
  await expect(row("Routes", "/queries/stream")).toContainText("—");
  await expect(row("Callers", "bootstrap")).toContainText("The interface");
  await expect(row("Callers", "No credential")).toContainText("210");
  await expect(row("Slowest requests", "/zones/import")).toContainText("4.21 s");
  await expect(row("Slowest requests", "/zones/import")).toContainText("3.9 s in line");
  // Beside the callers they have half the page, and end with the times they are read for.
  await page.setViewportSize({ width: 1300, height: 800 });
  for (const name of ["Routes", "Slowest requests"]) {
    const table = page.getByRole("region", { name }).locator("div").first();
    expect.soft(await table.evaluate((t) => t.scrollWidth - t.clientWidth), name).toBe(0);
  }
  await expect(row("Last failures", "/records/{recordId}")).toContainText("503");
  await expect(row("Failed sign-ins", "198.51.100.66")).toContainText("199");
});

test("the two traffic pages lead to each other and keep the range", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/traffic?range=15m`);
  const tabs = page.getByRole("navigation", { name: "Traffic" });
  await tabs.getByRole("link", { name: "API" }).click();
  await expect(page).toHaveURL(/\/traffic\/api\?range=15m$/);
  await expect(page.getByRole("button", { name: "15m" })).toHaveAttribute("aria-pressed", "true");

  // This page's own requests are among them.
  const callers = page.getByRole("region", { name: "Callers" });
  await expect(callers.getByRole("row").filter({ hasText: "The interface" }).first()).toBeVisible();

  await page.getByRole("button", { name: "24h" }).click();
  await tabs.getByRole("link", { name: "DNS" }).click();
  await expect(page).toHaveURL(/\/traffic\?range=24h$/);
});
