import { ceiling, fold, led, marks, millis, tick, value } from "#lib/trends.ts";
import type { Trends, TrendSeries } from "#lib/trends.ts";

import { expect, signIn, test } from "./fixtures";

/** series is a signal whose steps are the values given, each its own mean and highest. */
const series = (name: string, values: (number | null)[], unit = ""): TrendSeries => ({
  name,
  unit,
  peak: false,
  avg: values,
  max: values,
});

/** hour is an hour as a server answers it: 360 steps of ten seconds, and what each signal held at step i. */
function hour(signals: Record<string, (i: number) => number | null>, from = "2026-12-18T10:00:00Z"): Trends {
  return {
    range: "1h",
    step: 10,
    from,
    to: new Date(Date.parse(from) + 3590e3).toISOString(),
    series: Object.entries(signals).map(([name, at]) => {
      const values = Array.from({ length: 360 }, (_, i) => at(i));
      const peak = /p50|p99|disk/.test(name);
      const unit = /queries|requests|rate/.test(name) ? "/s" : "";
      return { ...series(name, values, unit), peak, avg: peak ? values.map(() => null) : values };
    }),
  } as Trends;
}

/** drawn is one signal of a range as the points of a chart. */
const drawn = (t: Trends, name: string) => fold(t).series.find((s) => s.name === name)!;

/** thin is a server asked once every thirty seconds, with what each of those answers gave. */
const thin = (name: string, of: (answer: number) => number) =>
  hour({ "dns.queries": (i) => (i % 3 === 0 ? 0.1 : 0), [name]: (i) => (i % 3 === 0 ? of(i / 3) : null) });

test("a range is drawn as points at round times, with the mean and the highest of their steps", () => {
  const cpu = (i: number) => (i < 3 ? 10 * (i + 1) : i < 6 ? null : 1);
  const got = fold(hour({ "process.cpu": cpu }));
  expect([got.step, got.series[0]!.avg.length]).toEqual([30, 120]);
  // Nothing was recorded in the second point, and it says so rather than zero.
  expect(got.series[0]!.avg.slice(0, 3)).toEqual([20, null, 1]);
  expect(got.series[0]!.max.slice(0, 3)).toEqual([30, null, 1]);

  // Asked ten seconds later, the points are the same ones, not each ten seconds on.
  const later = fold(hour({ "process.cpu": (i) => cpu(i + 1) }, "2026-12-18T10:00:10Z"));
  expect(later.from).toBe("2026-12-18T10:00:30.000Z");
  expect(later.series[0]!.avg.length).toBe(120);
  expect(later.series[0]!.avg.slice(0, 2)).toEqual([null, 1]);
});

test("one wrong name on a quiet server does not read as everything failing", () => {
  // Every fiftieth answer failed: two in a hundred, wherever the hundred ends.
  const got = drawn(thin("dns.nxdomain", (n) => (n % 50 === 0 ? 100 : 0)), "dns.nxdomain");
  expect(got.avg).not.toContain(null);
  expect(Math.max(...got.avg.map((v) => v ?? 0))).toBeLessThanOrEqual(3);
  expect(got.max).toEqual(got.avg);
});

test("a latency is drawn over a hundred answers, so one slow one is not the 99th percentile", () => {
  const p99 = (slow: number) => drawn(thin("dns.p99", (n) => (n >= 60 && n < 60 + slow ? 40 : 0.1)), "dns.p99").avg;
  expect(new Set(p99(1))).toEqual(new Set([0.1]));
  expect(p99(3).at(-1)).toBe(40);
});

test("a busy server's latency is the usual one, with the worst beside it", () => {
  const t = hour({ "dns.queries": () => 50, "dns.p99": (i) => (i === 4 ? 9 : 0.2) });
  const got = drawn(t, "dns.p99");
  expect(got.avg.slice(0, 3)).toEqual([0.2, 0.2, 0.2]);
  expect(got.max.slice(0, 3)).toEqual([0.2, 9, 0.2]);
});

test("a write stands where it happened, at the slowest there was", () => {
  const t = hour({ "write.rate": (i) => (i === 4 || i === 5 ? 0.1 : 0), "write.p99": (i) => (i === 4 ? 900 : i === 5 ? 20 : null) });
  expect(drawn(t, "write.p99").avg.slice(0, 4)).toEqual([null, 900, null, null]);

  // A follower makes no writes, and its disk takes those of the leader.
  const follower = hour({ "write.rate": () => 0, "write.disk": (i) => (i === 3 ? 4 : i === 4 ? 30 : null) });
  expect(drawn(follower, "write.disk").avg.slice(0, 3)).toEqual([null, 30, null]);
});

test("the highest rate counts only where it was enough to be one", () => {
  const burst = (usual: number, top: number) =>
    drawn(hour({ "dns.queries": (i) => (i === 1 ? top : usual) }), "dns.queries");
  expect(burst(1, 4).max[0]).toBe(2);
  expect(burst(100, 400).max[0]).toBe(400);
});

test("an axis names round times and values with a round half", () => {
  const from = new Date(2026, 11, 18, 10, 7);
  const t = { ...hour({ "process.cpu": () => 1 }), step: 30, from: from.toISOString() };
  const named = (most: number) => marks(t, 120, most).map((d) => `${d.getHours()}:${d.getMinutes()}`);
  expect(named(4)).toEqual(["10:15", "10:30", "10:45", "11:0"]);
  expect(named(2)).toEqual(["10:30", "11:0"]);

  expect([0.4, 11, 260, 7000].map((v) => ceiling(v))).toEqual([0.4, 20, 300, 8000]);
  expect(tick(0.25, "ms")).toBe("0.25");
  expect(tick(ceiling(1010 * 1024 ** 2, "B"), "B")).toBe("1 GiB");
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
    [45.25, "45.3"],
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
  await expect(page.getByText("one point every 30 s, from this server")).toBeVisible();

  const range = page.getByRole("group", { name: "Range" });
  await range.getByRole("button", { name: "1d" }).click();
  await expect(range.getByRole("button", { name: "1d" })).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByRole("slider", { name: "DNS queries over the last 1d" })).toBeVisible();
  await expect(page.getByText("one point every 10 min, from this server")).toBeVisible();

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
    /^(7[89]|80)$/,
  );
  await expect(page.getByText(/one point every/)).toBeHidden();

  // Another range has no such moment, so the address forgets it.
  await page.getByRole("group", { name: "Range" }).getByRole("button", { name: "7d" }).click();
  await expect(page).toHaveURL(/\/trends\?range=7d$/);
  await expect(page.getByText("one point every 2 h, from this server")).toBeVisible();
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
  await expect(queries).toHaveAttribute("aria-valuenow", "118");
  await expect(memory).toHaveAttribute("aria-valuenow", "118");
  await expect(page.getByText("one point every 30 s")).toBeHidden();

  await page.keyboard.press("Escape");
  await expect(page.getByText("one point every 30 s, from this server")).toBeVisible();
});

test("a server with little to do reads by the minute, and says what there was none of", async ({ page, server }) => {
  await page.route("**/api/v1/trends?*", async (route) => {
    const response = await route.fetch();
    const json = await response.json();
    for (const s of json.series) {
      const v = s.name === "dns.queries" ? 0.05 : /^(dns.dropped|write.rate|write.oldest)$/.test(s.name) ? 0 : null;
      if (/^(dns|write)\./.test(s.name)) for (let i = 0; i < s.avg.length; i++) s.avg[i] = s.max[i] = v;
    }
    await route.fulfill({ response, json });
  });
  await signIn(page, server);
  await page.goto(`${server.url}/trends`);

  const queries = page.getByRole("region", { name: "DNS queries" });
  await expect(queries).toContainText("/min");
  await expect(queries).toContainText("3 answered");
  await expect(page.getByRole("region", { name: "Write latency" })).toContainText("No writes on this server in this range.");
  await expect(page.getByRole("region", { name: "Oldest write under way" })).toContainText("None was under way for long.");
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
      if (s.name === "cluster.contact") [s.avg[n - 12], s.max[n - 12]] = [40, 40];
      if (s.name === "cluster.unapplied") for (const i of [n - 12, n - 2, n - 1]) [s.avg[i], s.max[i]] = [0, 0];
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
