/**
 * What a server measured over time, as the overview and the trends draw it (D59).
 */

import { api } from "#lib/api/index.ts";
import type { Trends, TrendSeries } from "#lib/api/index.ts";

export type { Trends, TrendSeries };
export type TrendRange = Trends["range"];

/** The ranges there are, each one round of the server's trends. */
export const ranges: TrendRange[] = ["1h", "1d", "7d", "30d", "1y"];

/** loadTrends reads one range of the signals named. */
export function loadTrends(range: TrendRange, series: string[]): Promise<Trends> {
  return api.get("/trends", { query: { range, series } });
}

/** at is when step i of a range starts. */
export function at(t: Trends, i: number): Date {
  return new Date(new Date(t.from).getTime() + i * t.step * 1000);
}

/** stepAt is the step of a range that holds when, or the nearest end of it. */
export function stepAt(t: Trends, when: Date): number {
  const from = new Date(t.from).getTime();
  const last = Math.round((new Date(t.to).getTime() - from) / (t.step * 1000));
  const i = Math.floor((when.getTime() - from) / (t.step * 1000));
  return Math.max(0, Math.min(last, i));
}

/** How far back each range reaches: its steps times their length. */
const reach: Record<TrendRange, number> = {
  "1h": 360 * 10e3,
  "1d": 1440 * 60e3,
  "7d": 672 * 900e3,
  "30d": 744 * 3600e3,
  "1y": 400 * 86400e3,
};

/** rangeFor is the shortest range that still reaches back to when. */
export function rangeFor(when: Date, now = new Date()): TrendRange {
  const back = now.getTime() - when.getTime();
  return ranges.find((r) => back < reach[r]) ?? "1y";
}

/** spacing says how far apart the steps of a range are. */
export function spacing(step: number): string {
  if (step < 60) return `every ${step} s`;
  if (step === 60) return "every minute";
  if (step < 3600) return `every ${step / 60} min`;
  return step === 3600 ? "every hour" : "every day";
}

/** Chart is one chart of a server's trends: what it draws, and in which group. */
export interface Chart {
  title: string;
  group: "DNS" | "API" | "Writes" | "Resources" | "Cluster";
  lines: { name: string; label: string; tone: "ink" | "mute" | "faint" | "crit" }[];
  /**
   * quiet is the signal whose zero is a step with nothing to measure, such as
   * a latency where nothing was asked. The line is carried across such steps,
   * and broken only where nothing was recorded at all.
   */
  quiet?: string;
  /** share says the lines are shares of quiet, drawn over a minute where a step is shorter. */
  share?: boolean;
  /** leads is a signal a leader records too, so a step it holds and the line does not is one led in. */
  leads?: string;
}

/** spentOn is what the parts of a write's time are called (D64). */
export const spentOn = { queue: "in line", log: "cluster log", work: "the change" };

/**
 * charts are what the trends are drawn as: each line is a signal, and the
 * colour says only whether it counts something failing.
 */
export const charts: Chart[] = [
  {
    title: "DNS queries",
    group: "DNS",
    lines: [
      { name: "dns.queries", label: "answered", tone: "ink" },
      { name: "dns.dropped", label: "dropped", tone: "crit" },
    ],
  },
  {
    title: "DNS answers that failed",
    group: "DNS",
    quiet: "dns.queries",
    share: true,
    lines: [
      { name: "dns.nxdomain", label: "NXDOMAIN", tone: "ink" },
      { name: "dns.refused", label: "REFUSED", tone: "mute" },
      { name: "dns.servfail", label: "SERVFAIL", tone: "crit" },
    ],
  },
  {
    title: "DNS latency",
    group: "DNS",
    quiet: "dns.queries",
    lines: [
      { name: "dns.p99", label: "p99", tone: "ink" },
      { name: "dns.p50", label: "median", tone: "mute" },
    ],
  },
  {
    title: "API requests",
    group: "API",
    lines: [
      { name: "api.requests", label: "all", tone: "ink" },
      { name: "api.4xx", label: "refused", tone: "mute" },
      { name: "api.5xx", label: "failed", tone: "crit" },
    ],
  },
  {
    title: "API latency",
    group: "API",
    quiet: "api.requests",
    lines: [
      { name: "api.p99", label: "p99", tone: "ink" },
      { name: "api.p50", label: "median", tone: "mute" },
    ],
  },
  {
    title: "Write latency",
    group: "Writes",
    quiet: "write.rate",
    lines: [
      { name: "write.p99", label: "p99", tone: "ink" },
      { name: "write.p50", label: "median", tone: "mute" },
    ],
  },
  {
    title: "Where a write's time goes",
    group: "Writes",
    quiet: "write.rate",
    lines: [
      { name: "write.queue", label: spentOn.queue, tone: "ink" },
      { name: "write.log", label: spentOn.log, tone: "mute" },
      { name: "write.work", label: spentOn.work, tone: "faint" },
    ],
  },
  {
    title: "Oldest write under way",
    group: "Writes",
    lines: [{ name: "write.oldest", label: "so far", tone: "ink" }],
  },
  { title: "CPU", group: "Resources", lines: [{ name: "process.cpu", label: "of one core", tone: "ink" }] },
  {
    title: "Memory",
    group: "Resources",
    lines: [
      { name: "process.resident", label: "resident", tone: "ink" },
      { name: "process.heap", label: "heap", tone: "mute" },
    ],
  },
  {
    title: "Storage",
    group: "Resources",
    lines: [
      { name: "storage.database", label: "database", tone: "ink" },
      { name: "storage.raft", label: "cluster log", tone: "mute" },
    ],
  },
  {
    title: "Leader contact",
    group: "Cluster",
    leads: "cluster.unapplied",
    lines: [{ name: "cluster.contact", label: "since last heard", tone: "ink" }],
  },
  {
    title: "Entries not yet applied",
    group: "Cluster",
    lines: [{ name: "cluster.unapplied", label: "entries", tone: "ink" }],
  },
  {
    title: "Cluster log on disk",
    group: "Cluster",
    quiet: "write.rate",
    lines: [{ name: "write.disk", label: "p99", tone: "ink" }],
  },
];

/** holds says whether any line of the charts has a value to draw over the range. */
export function holds(t: Trends | null, drawn: Chart[]): boolean {
  const names = new Set(drawn.flatMap((c) => c.lines.map((l) => l.name)));
  return (t?.series ?? []).some((s) => names.has(s.name) && latest(s) >= 0);
}

/** signalsOf is every signal a set of charts draws, and those they read beside them. */
export function signalsOf(drawn: Chart[]): string[] {
  const read = drawn.flatMap((c) => [...c.lines.map((l) => l.name), c.quiet, c.leads]);
  return [...new Set(read.filter((n): n is string => n !== undefined))];
}

/**
 * reading is the value a step is drawn at: its mean, or for a quantile, which
 * has no mean, the highest one the step saw.
 */
export function reading(s: TrendSeries, i: number): number | null {
  return (s.peak ? s.max[i] : s.avg[i]) ?? null;
}

/** latest is the newest step that holds anything, or -1. */
export function latest(s: TrendSeries): number {
  for (let i = s.max.length - 1; i >= 0; i--) if (reading(s, i) !== null) return i;
  return -1;
}

/**
 * bridges are the stretches a line is carried across, as the steps either
 * side of each: every step between holds nothing because quiet was zero there,
 * so there was nothing to measure. A step nothing was recorded in at all
 * breaks the line, as before.
 */
export function bridges(s: TrendSeries, quiet: TrendSeries | undefined): [number, number][] {
  const out: [number, number][] = [];
  if (!quiet) return out;
  let last = -1;
  let calm = true;
  for (let i = 0; i < s.max.length; i++) {
    if (reading(s, i) !== null) {
      if (last >= 0 && calm && i > last + 1) out.push([last, i]);
      last = i;
      calm = true;
    } else if (reading(quiet, i) !== 0) {
      calm = false;
    }
  }
  return out;
}

/**
 * overAMinute is a share drawn over the minute up to each step, weighed by
 * what it is a share of: one NXDOMAIN among the few answers of ten seconds
 * reads as the minute it was part of, not as a fifth of everything. A range
 * whose steps are a minute or longer is drawn as it was recorded.
 */
export function overAMinute(s: TrendSeries, of: TrendSeries, step: number): TrendSeries {
  const n = Math.round(60 / step);
  if (n <= 1) return s;
  const avg = s.max.map((_, i) => {
    if (reading(of, i) === null) return null;
    let part = 0;
    let whole = 0;
    for (let j = Math.max(0, i - n + 1); j <= i; j++) {
      const w = reading(of, j);
      const v = reading(s, j);
      if (w && v !== null) {
        part += v * w;
        whole += w;
      }
    }
    return whole > 0 ? part / whole : null;
  });
  return { ...s, avg, max: avg };
}

/** led says whether a member led at step i: it recorded leads there, and nothing of s. */
export function led(s: TrendSeries, leads: TrendSeries | undefined, i: number): boolean {
  return leads !== undefined && reading(s, i) === null && reading(leads, i) !== null;
}

/** Summary is one series over its range, as `weg trends` prints it. */
export interface Summary {
  min: number | null;
  avg: number | null;
  max: number | null;
  last: number | null;
}

/** summarise reads a series as four numbers; a quantile has no mean. */
export function summarise(s: TrendSeries): Summary {
  let min: number | null = null;
  let max: number | null = null;
  let last: number | null = null;
  let sum = 0;
  let n = 0;
  for (let i = 0; i < s.max.length; i++) {
    const v = reading(s, i);
    if (v !== null) {
      min = min === null ? v : Math.min(min, v);
      last = v;
      sum += v;
      n++;
    }
    const top = s.max[i];
    if (top != null) max = max === null ? top : Math.max(max, top);
  }
  return { min, avg: n > 0 && !s.peak ? sum / n : null, max, last };
}

/**
 * value writes a number as a person reads it: bytes in binary units, the rest
 * with two decimals at most, and below one with two significant digits, so
 * that a small value does not read as none.
 */
export function value(v: number | null, unit: string): string {
  if (v === null) return "—";
  if (unit === "B" || unit === "B/s") return bytes(v) + (unit === "B/s" ? "/s" : "");
  if (Number.isInteger(v) || Math.abs(v) >= 100) return Math.round(v).toLocaleString("en");
  if (Math.abs(v) < 1) return String(Number(v.toPrecision(2)));
  return String(Math.round(v * 100) / 100);
}

/**
 * millis writes a duration given in milliseconds, in seconds from one second
 * on, the way the server words a finding about it.
 */
export function millis(ms: number): string {
  if (ms >= 1000) return `${value(ms / 1000, "")} s`;
  return ms < 1 ? "under 1 ms" : `${value(ms, "ms")} ms`;
}

/** tick is a value on an axis, short enough to sit in its margin. */
export function tick(v: number, unit: string): string {
  if (unit === "B" || unit === "B/s") return bytes(v).replace(".0 ", " ");
  if (v >= 1e6) return `${trim(v / 1e6)}M`;
  if (v >= 1e3) return `${trim(v / 1e3)}k`;
  return trim(v);
}

function trim(v: number): string {
  return String(Math.round(v * 10) / 10);
}

function bytes(n: number): string {
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let i = 0;
  while (Math.abs(n) >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  return i === 0 ? `${Math.round(n)} B` : `${n.toFixed(1)} ${units[i]}`;
}

/**
 * ceiling is the top of an axis: the next 1, 2 or 5 times a power of ten
 * above the highest value, and 1 when there is nothing to show. Bytes step
 * within their binary unit, so the top reads 50 MiB rather than 47.7.
 */
export function ceiling(top: number, unit = ""): number {
  if (!(top > 0)) return 1;
  if (unit === "B" || unit === "B/s") {
    const scale = 1024 ** Math.max(0, Math.min(4, Math.floor(Math.log(top) / Math.log(1024))));
    return scale * ceiling(top / scale);
  }
  const power = 10 ** Math.floor(Math.log10(top));
  for (const m of [1, 2, 5, 10]) if (top <= m * power) return m * power;
  return 10 * power;
}

/** moment is a step's time the way its range is read: the time of day in a day, the date in a year. */
export function moment(d: Date, range: TrendRange, precise = false): string {
  switch (range) {
    case "1h":
      return d.toLocaleTimeString(undefined, {
        hour: "2-digit",
        minute: "2-digit",
        second: precise ? "2-digit" : undefined,
      });
    case "1d":
      return precise
        ? d.toLocaleString(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })
        : d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
    case "7d":
    case "30d":
      return precise
        ? d.toLocaleString(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })
        : d.toLocaleDateString(undefined, { month: "short", day: "numeric" });
    case "1y":
      return precise
        ? d.toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" })
        : d.toLocaleDateString(undefined, { month: "short", year: "2-digit" });
  }
}
