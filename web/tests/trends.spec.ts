import { bridges, led, millis, overAMinute, value } from "#lib/trends.ts";
import type { TrendSeries } from "#lib/trends.ts";

import { expect, signIn, test } from "./fixtures";

/** series is a signal whose steps are the values given, each its own mean and highest. */
const series = (name: string, values: (number | null)[]): TrendSeries => ({
  name,
  unit: "",
  peak: false,
  avg: values,
  max: values,
});

test("a line is carried across steps with nothing to measure, and broken where nothing was recorded", () => {
  // The share has a value where something was asked. Between the first two
  // readings nothing was; before the third the server recorded nothing at all.
  const share = series("dns.nxdomain", [10, null, null, 20, null, 30]);
  const asked = series("dns.queries", [2, 0, 0, 2, null, 2]);
  expect(bridges(share, asked)).toEqual([[0, 3]]);
  expect(bridges(share, undefined)).toEqual([]);
});

test("a share is drawn over the minute before each step, weighed by what it is a share of", () => {
  const share = series("dns.nxdomain", [0, 50, null, 0, null]);
  const answered = series("dns.queries", [9, 1, 0, 10, null]);
  const got = overAMinute(share, answered, 10);
  // One failed of ten answered, then nothing asked, then ten more answered
  // well; the step the server recorded nothing in stays empty.
  expect(got.avg).toEqual([0, 5, 5, 2.5, null]);
  expect(got.max).toEqual(got.avg);
  // A minute's step is already a minute.
  expect(overAMinute(share, answered, 60)).toBe(share);
});

test("a step a member recorded without a leader contact is one it led in", () => {
  const contact = series("cluster.contact", [null, 30, null]);
  const unapplied = series("cluster.unapplied", [0, 0, null]);
  expect([0, 1, 2].map((i) => led(contact, unapplied, i))).toEqual([true, false, false]);
  expect(led(contact, undefined, 0)).toBe(false);
});

test("a small value keeps its digits rather than reading as none", () => {
  // A rare drop or an idle CPU rounded to "0" reads as nothing having happened.
  for (const [v, want] of [
    [0, "0"],
    [0.0012, "0.0012"],
    [0.000012, "0.000012"],
    [0.04, "0.04"],
    [0.456, "0.46"],
    [2.346, "2.35"],
    [250.4, "250"],
  ] as const) {
    expect(value(v, "/s"), `value(${v})`).toBe(want);
  }
});

test("a duration reads in seconds from one second on", () => {
  for (const [v, want] of [
    [0, "under 1 ms"],
    [42, "42 ms"],
    [999, "999 ms"],
    [1000, "1 s"],
    [6200, "6.2 s"],
  ] as const) {
    expect(millis(v), `millis(${v})`).toBe(want);
  }
});

const charts = [
  "DNS queries",
  "DNS answers that failed",
  "DNS latency",
  "API requests",
  "API latency",
  "CPU",
  "Memory",
  "Storage",
  "Write latency",
  "Where a write's time goes",
  "Oldest write under way",
];

test("the trends draw what the server did, over the range asked", async ({ page, server }) => {
  await signIn(page, server);
  await page.getByLabel("Sections").getByRole("link", { name: "Trends" }).click();

  for (const title of charts) {
    await expect(page.getByRole("slider", { name: `${title} over the last 1h` })).toBeVisible();
  }
  for (const name of ["DNS", "API", "Writes", "Resources"]) {
    await expect(page.getByRole("heading", { name, exact: true })).toBeVisible();
  }
  await expect(page.getByText("one value every 10 s, kept by this server")).toBeVisible();

  const range = page.getByRole("group", { name: "Range" });
  await range.getByRole("button", { name: "1d" }).click();
  await expect(range.getByRole("button", { name: "1d" })).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByRole("slider", { name: "DNS queries over the last 1d" })).toBeVisible();
  await expect(page.getByText("one value every minute, kept by this server")).toBeVisible();

  // The range is in the address, so a reload or a link keeps it.
  await expect(page).toHaveURL(/\/trends\?range=1d$/);
  await page.reload();
  await expect(range.getByRole("button", { name: "1d" })).toHaveAttribute("aria-pressed", "true");
});

test("a moment in the address is where the cursor starts", async ({ page, server }) => {
  await signIn(page, server);
  const twentyMinutesAgo = new Date(Date.now() - 20 * 60e3).toISOString();
  await page.goto(`${server.url}/trends?range=1h&at=${encodeURIComponent(twentyMinutesAgo)}`);

  await expect(page.getByRole("slider", { name: "API latency over the last 1h" })).toHaveAttribute(
    "aria-valuenow",
    /^23[7-9]$/,
  );
  await expect(page.getByText(/one value every/)).toBeHidden();

  // Another range has no such moment, so the address forgets it.
  await page.getByRole("group", { name: "Range" }).getByRole("button", { name: "7d" }).click();
  await expect(page).toHaveURL(/\/trends\?range=7d$/);
  await expect(page.getByText("one value every 15 min, kept by this server")).toBeVisible();
});

// The server reads its counters every ten seconds and a value is the
// difference of two readings, so the first one is there within twenty.
test("what the server measured turns up, and reads as a table too", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/trends`);

  const memory = page.getByRole("region", { name: "Memory" });
  await expect(memory.getByText(/MiB resident/)).toBeVisible({ timeout: 40_000 });

  await memory.getByText("As a table").click();
  const row = memory.getByRole("row", { name: /resident/ });
  await expect(row).toContainText("MiB");
});

test("one cursor reads the same moment in every chart", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/trends`);

  const queries = page.getByRole("slider", { name: "DNS queries over the last 1h" });
  const memory = page.getByRole("slider", { name: "Memory over the last 1h" });

  await queries.focus();
  await page.keyboard.press("ArrowLeft");
  await expect(queries).toHaveAttribute("aria-valuenow", "358");
  await expect(memory).toHaveAttribute("aria-valuenow", "358");
  await expect(page.getByText("one value every 10 s")).toBeHidden();

  await page.keyboard.press("Escape");
  await expect(page.getByText("one value every 10 s, kept by this server")).toBeVisible();
});

test("the trends say what this process has answered since it started", async ({ page, server }) => {
  await signIn(page, server);
  await page.goto(`${server.url}/trends`);

  // Exact, because the charts have headings of their own, such as "DNS latency".
  for (const name of ["Answers", "Questions", "Latency"]) {
    await expect(page.getByRole("heading", { name, exact: true })).toBeVisible();
  }
});

test("the overview draws DNS over the day, and leads to the rest", async ({ page, server }) => {
  await signIn(page, server);

  const trends = page.getByRole("region", { name: "Trends" });
  await expect(trends.getByRole("slider")).toHaveCount(3);
  for (const title of ["DNS queries", "DNS answers that failed", "DNS latency"]) {
    await expect(trends.getByRole("slider", { name: `${title} over the last 1d` })).toBeVisible();
  }
  // No range to choose here: that is what the trends page is for.
  await expect(page.getByRole("group", { name: "Range" })).toHaveCount(0);

  await trends.getByRole("link", { name: "All trends" }).click();
  await expect(page).toHaveURL(/\/trends\?range=1d$/);
  await expect(page.getByRole("slider", { name: "API latency over the last 1d" })).toBeVisible();
});

// The leader has nobody to hear from, so its contact reads as leading rather
// than as the last one it had while it followed.
test("a member that leads now says so where its contact would be", async ({ page, server }) => {
  await page.route("**/api/v1/trends?*", async (route) => {
    const response = await route.fetch();
    const json = await response.json();
    for (const s of json.series) {
      const n = s.avg.length;
      if (s.name === "cluster.contact") [s.avg[n - 4], s.max[n - 4]] = [40, 40];
      if (s.name === "cluster.unapplied") for (const i of [n - 4, n - 2, n - 1]) [s.avg[i], s.max[i]] = [0, 0];
    }
    await route.fulfill({ response, json });
  });
  await signIn(page, server);
  await page.getByLabel("Sections").getByRole("link", { name: "Trends" }).click();

  const contact = page.getByRole("region", { name: "Leader contact" });
  await expect(contact).toContainText("Is the leader");
  await expect(page.getByRole("slider", { name: "Leader contact over the last 1h" })).toHaveAttribute(
    "aria-valuetext",
    /: Is the leader$/,
  );
});

// D61: the cluster's signals are a group of their own, there only where the
// server records them, which the single server these tests run does not.
test("the cluster is drawn only where there is one", async ({ page, server }) => {
  await signIn(page, server);
  await page.getByLabel("Sections").getByRole("link", { name: "Trends" }).click();
  await expect(page.getByRole("slider", { name: "DNS queries over the last 1h" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Cluster", exact: true })).toHaveCount(0);

  await page.route("**/api/v1/trends?*", async (route) => {
    const response = await route.fetch();
    const json = await response.json();
    for (const s of json.series) {
      if (s.name === "cluster.contact") {
        s.avg[s.avg.length - 1] = 40;
        s.max[s.max.length - 1] = 60;
      }
    }
    await route.fulfill({ response, json });
  });
  await page.getByRole("group", { name: "Range" }).getByRole("button", { name: "1d" }).click();
  await expect(page.getByRole("heading", { name: "Cluster", exact: true })).toBeVisible();
  await expect(page.getByRole("slider", { name: "Leader contact over the last 1d" })).toBeVisible();
  await expect(
    page.getByRole("slider", { name: "Entries not yet applied over the last 1d" }),
  ).toBeVisible();
  await expect(page.getByRole("slider", { name: "Cluster log on disk over the last 1d" })).toBeVisible();
});
