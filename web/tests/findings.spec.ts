import { rangeFor, stepAt } from "#lib/trends.ts";
import type { Trends } from "#lib/trends.ts";

import { expect, signIn, test } from "./fixtures";

test("a moment is found in its range, and in the shortest range that reaches it", () => {
  const hour = { range: "1h", step: 10, from: "2026-12-18T10:00:00Z", to: "2026-12-18T10:59:50Z", series: [] } as Trends;
  expect(stepAt(hour, new Date("2026-12-18T10:00:00Z"))).toBe(0);
  expect(stepAt(hour, new Date("2026-12-18T10:00:19Z"))).toBe(1);
  expect(stepAt(hour, new Date("2026-12-18T10:59:59Z"))).toBe(359);
  // Outside the range, the nearest end of it.
  expect(stepAt(hour, new Date("2026-12-18T09:00:00Z"))).toBe(0);
  expect(stepAt(hour, new Date("2026-12-18T12:00:00Z"))).toBe(359);

  const now = new Date("2026-12-18T12:00:00Z");
  const back = (minutes: number) => new Date(now.getTime() - minutes * 60e3);
  expect(rangeFor(back(20), now)).toBe("1h");
  expect(rangeFor(back(120), now)).toBe("1d");
  expect(rangeFor(back(3 * 24 * 60), now)).toBe("7d");
  expect(rangeFor(back(20 * 24 * 60), now)).toBe("30d");
  expect(rangeFor(back(60 * 24 * 60), now)).toBe("1y");
});

const minutesAgo = (n: number) => new Date(Date.now() - n * 60e3).toISOString();

const finding = {
  member: "ns2",
  value: 0,
  peak: 0,
  usual: null,
  ended: null,
};

test("the overview leads with what is wrong, and shows where in the trends", async ({ page, server }) => {
  await page.route("**/api/v1/findings", (route) =>
    route.fulfill({
      json: {
        verdict: "crit",
        // Newest first, as the server answers.
        findings: [
          {
            ...finding,
            member: "ns3",
            rule: "member.unreachable",
            signal: "",
            severity: "warn",
            summary: "Could not ask ns3: not reached: connection refused",
            started: minutesAgo(1),
          },
          {
            ...finding,
            rule: "unusual.dns.nxdomain",
            signal: "dns.nxdomain",
            severity: "warn",
            summary: "The NXDOMAIN share at 61%, usually 3%",
            started: minutesAgo(20),
            ended: minutesAgo(10),
            usual: 3,
          },
          {
            ...finding,
            rule: "storage.low",
            signal: "storage.free_share",
            severity: "crit",
            summary: "512.0 MiB free where the database is (1%)",
            started: minutesAgo(120),
          },
        ],
      },
    }),
  );
  await signIn(page, server);

  // What is open now stands in the first line, the critical first; what has
  // ended does not.
  const stands = page.getByRole("list", { name: "How this server stands" });
  const items = stands.getByRole("listitem");
  await expect(stands.getByText("ns2: 512.0 MiB free where the database is (1%)")).toBeVisible();
  await expect(stands.getByText("ns3: Could not ask ns3")).toBeVisible();
  await expect(stands.getByText(/NXDOMAIN/)).toHaveCount(0);
  const texts = await items.allTextContents();
  expect(texts.findIndex((t) => t.includes("512.0 MiB"))).toBeLessThan(texts.findIndex((t) => t.includes("ns3:")));

  // The last day lists all three, the one that ended among them.
  const list = page.getByRole("region", { name: "Findings" });
  const ended = list.getByRole("listitem").filter({ hasText: "NXDOMAIN" });
  await expect(ended).toContainText("ended 10 min ago");
  await expect(list.getByRole("listitem").filter({ hasText: "512.0 MiB" })).toContainText("still open");
  // One about DNS leads to who asked as well; a full disk was asked by nobody.
  await expect(ended.getByRole("link", { name: "Who asked" })).toHaveAttribute("href", "/traffic?range=1h");
  await expect(list.getByRole("link", { name: "Who asked" })).toHaveCount(1);
  // Nothing in the trends stands behind a member that did not answer.
  await expect(
    list.getByRole("listitem").filter({ hasText: "Could not ask" }).getByRole("link", { name: "Show in trends" }),
  ).toHaveCount(0);

  // Twenty minutes back is inside the hour: the trends open on it, at that moment.
  await ended.getByRole("link", { name: "Show in trends" }).click();
  await expect(page).toHaveURL(/\/trends\?range=1h&at=/);
  const range = page.getByRole("group", { name: "Range" });
  await expect(range.getByRole("button", { name: "1h" })).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByRole("slider", { name: "DNS queries over the last 1h" })).toHaveAttribute(
    "aria-valuenow",
    /^23[7-9]$/,
  );
  await expect(page.getByText(/one value every/)).toBeHidden();

  // Two hours back is past the hour, so the day is shown, at that moment.
  await page.goBack();
  await list.getByRole("listitem").filter({ hasText: "512.0 MiB" }).getByRole("link", { name: "Show in trends" }).click();
  await expect(range.getByRole("button", { name: "1d" })).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByRole("slider", { name: "DNS queries over the last 1d" })).toHaveAttribute(
    "aria-valuenow",
    /^1(31[6-9]|32[0-1])$/,
  );
});

test("with nothing wrong, the overview says so once", async ({ page, server }) => {
  await page.route("**/api/v1/findings", (route) => route.fulfill({ json: { verdict: "ok", findings: [] } }));
  await signIn(page, server);

  await expect(page.getByRole("list", { name: "How this server stands" }).getByText("Nothing unusual")).toBeVisible();
  await expect(page.getByRole("region", { name: "Findings" })).toHaveCount(0);
});
