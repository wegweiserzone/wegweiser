/**
 * The report over whole days (D66).
 */

import { changed, lasted, queriesADay } from "#lib/report.ts";
import type { Report, ReportPeriod } from "#lib/report.ts";
import { at } from "#lib/trends.ts";

import { expect, signIn, test } from "./fixtures";

const midnight = new Date(new Date().toISOString().slice(0, 10)).getTime();

/** period is so many days up to back days before today, each with the queries asked for. */
function period(days: number, back: number, queries: (i: number) => number): ReportPeriod {
  const all = Array.from({ length: days }, (_, i) => ({
    day: new Date(midnight - (back + days - i) * 86_400e3).toISOString().slice(0, 10),
    queries: queries(i),
    recorded: queries(i) > 0 ? 86_400 : 0,
  }));
  return {
    days: all,
    queries: all.reduce((sum, d) => sum + d.queries, 0),
    nxdomain: 70,
    refused: 0,
    servfail: 0,
    dropped: 0,
    dnsLatency: { p50: 0.1, p99: 2.5, bounds: [], counts: [] },
    requests: 12,
    failed: 0,
    signInsRefused: 3,
    writes: 0,
    zones: [
      { zone: "example.com.", count: 5000 },
      { zone: null, count: 40 },
    ],
    estimated: false,
    findings: 0,
    findingSeconds: 0,
  };
}

function report(range: Report["range"], days: number, queries: (i: number) => number): Report {
  return {
    range,
    from: new Date(midnight - days * 86_400e3).toISOString(),
    to: new Date(midnight).toISOString(),
    period: period(days, 0, queries),
    findings: [],
    changes: { made: 0, automatic: 0, before: 0, actors: [], zones: [] },
    members: [{ member: null, recorded: 100, queries: 7000 }],
  };
}

test("a year is drawn by the week, at the mean of the days that were recorded", () => {
  const year = queriesADay(report("1y", 365, (i) => (i < 8 ? 100 : i === 8 ? 0 : 200)));
  const [now] = year.series;
  expect(now!.avg.length).toBe(52);
  expect(now!.avg.slice(0, 2)).toEqual([100, 200]);
  // Each week starts on a day the report has, whatever the time zone here.
  const first = at(year, 0);
  expect([first.getHours(), first.getMinutes()]).toEqual([0, 0]);

  const week = report("7d", 7, (i) => (i === 0 ? 0 : 1000));
  expect(queriesADay(week).series[0]!.avg).toEqual([null, 1000, 1000, 1000, 1000, 1000, 1000]);

  // Thirty days before begin on another weekday, so only their mean compares.
  const month = report("30d", 30, () => 1000);
  month.before = period(30, 30, (i) => (i % 2 ? 100 : 300));
  expect(new Set(queriesADay(month).series[1]!.avg)).toEqual(new Set([200]));

  // A week of the year before has every weekday, so it is the mark on its own.
  const years = report("1y", 365, () => 1000);
  years.before = period(365, 365, (i) => (i < 8 ? 100 : 300));
  expect(queriesADay(years).series[1]!.avg.slice(0, 3)).toEqual([100, 300, 300]);
});

test("a change and a time are said the way a person would", () => {
  expect([changed(112, 100), changed(50, 100), changed(1001, 1000), changed(920, 10), changed(5, 0), changed(0, 0)]).toEqual([
    "+12%",
    "−50%",
    "same",
    "92×",
    "—",
    "same",
  ]);
  expect([lasted(20), lasted(1500), lasted(5400), lasted(200_000)]).toEqual([
    "under a minute",
    "25 min",
    "1 h 30 min",
    "2 d 7 h",
  ]);
});

test("the page sets the days beside those before, and says who is missing", async ({ page, server }) => {
  const full = report("7d", 7, () => 1000);
  full.before = period(7, 7, () => 500);
  full.period.findings = 2;
  full.period.findingSeconds = 5400;
  full.findings = [
    {
      member: "ns2",
      rule: "unusual.dns.nxdomain",
      severity: "crit",
      times: 2,
      seconds: 5400,
      summary: "The NXDOMAIN share at 61%, usually 3%",
      last: new Date(midnight - 3600e3).toISOString(),
    },
  ];
  full.changes = {
    made: 4,
    automatic: 2,
    before: 4,
    actors: [{ value: "ci", count: 4 }],
    zones: [{ value: "example.com.", count: 4 }],
  };
  full.members = [
    { member: "ns1", recorded: 100, queries: 4000, peak: 12, peakDay: full.period.days[2]!.day },
    { member: "ns2", recorded: 99.5, queries: 3000 },
    { member: "ns3", recorded: 0, queries: 0, trouble: "not reached: connection refused" },
  ];
  await page.route("**/api/v1/report?**", (route) => route.fulfill({ json: full }));
  await signIn(page, server);
  await page.goto(`${server.url}/report`);

  await expect(page.getByText("ns3: not reached: connection refused")).toBeVisible();
  await expect(page.getByRole("row", { name: /^Answered/ })).toContainText("+100%");
  await expect(page.getByRole("row", { name: /^Median latency 0.1 ms/ })).toBeVisible();
  await expect(page.getByRole("row", { name: /^NXDOMAIN/ })).toContainText("1.0%");
  await expect(page.getByRole("row", { name: /NXDOMAIN share at 61%/ })).toContainText("1 h 30 min");
  await expect(page.getByRole("region", { name: "Changes by" })).toContainText("wrote 2 more on its own");
  await expect(page.getByRole("region", { name: "Queries a day" })).toContainText("500 in the 7 days before");

  // On paper there is the report, on white, and nothing to press.
  await page.evaluate(() => window.dispatchEvent(new Event("beforeprint")));
  await page.emulateMedia({ media: "print" });
  await expect(page.getByRole("button", { name: "Print" })).toBeHidden();
  await expect(page.getByRole("navigation", { name: "Sections" })).toBeHidden();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  expect(await page.evaluate(() => document.documentElement.scrollHeight > window.innerHeight)).toBe(true);
  await page.evaluate(() => window.dispatchEvent(new Event("afterprint")));
  await expect(page.locator("html")).not.toHaveAttribute("data-theme");
});

test("a server without a whole day says when the first report is there", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/report`);
  await expect(page.getByRole("heading", { name: "No whole day yet" })).toBeVisible();

  await page.getByRole("button", { name: "30d" }).click();
  await expect(page).toHaveURL(/range=30d/);
  await expect(page.getByRole("button", { name: "Print" })).toBeDisabled();
});
