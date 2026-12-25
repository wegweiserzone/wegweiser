/**
 * Who asks, and for what (D62).
 */

import { createSocket } from "node:dgram";

import { askedAround, late, share } from "#lib/traffic.ts";
import type { TopQueries } from "#lib/traffic.ts";

import { expect, signIn, test } from "./fixtures";
import { started } from "./server";

const now = new Date("2026-12-25T12:00:00Z");
const back = (minutes: number) => new Date(now.getTime() - minutes * 60e3);

test("a finding leads to the shortest list that reaches it, and to none past a day", () => {
  expect(askedAround(back(5), now)).toBe("/traffic?range=15m");
  expect(askedAround(back(40), now)).toBe("/traffic?range=1h");
  expect(askedAround(back(600), now)).toBe("/traffic?range=24h");
  expect(askedAround(back(25 * 60), now)).toBeUndefined();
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
  await new Promise((sent) =>
    socket.send(
      Buffer.concat([Buffer.from([1, 2, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0]), ...labels, Buffer.from([0, 0, 1, 0, 1])]),
      Number(dns.slice(at + 1)),
      dns.slice(0, at),
      sent,
    ),
  );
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
