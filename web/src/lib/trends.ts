/**
 * What a server measured over time, as the overview and the trends draw it (D59).
 */

import { api } from "#lib/api/index.ts";
import type { Trends, TrendSeries } from "#lib/api/index.ts";

export type { Trends, TrendSeries };
export type TrendRange = Trends["range"];

/** The ranges there are, each one round of the server's trends. */
export const ranges: TrendRange[] = ["1h", "1d", "7d", "30d", "1y"];

/** loadTrends reads one range of the signals named, folded into the points it is drawn as. */
export async function loadTrends(range: TrendRange, series: string[]): Promise<Trends> {
  return fold(await api.get("/trends", { query: { range, series } }));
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

/** spacing says how far apart the points of a range are. */
export function spacing(step: number): string {
  if (step < 60) return `every ${step} s`;
  if (step < 3600) return `every ${step / 60} min`;
  if (step < 86400) return `every ${step / 3600} h`;
  return step === 86400 ? "a day" : "a week";
}

export type Tone = "ink" | "mute" | "faint" | "crit";

/** Line is one signal of a chart: what the legend calls it, and its colour. */
export interface Line {
  name: string;
  label: string;
  tone: Tone;
  /** on are the signals its column stands on, where columns are stacked. */
  on?: string[];
  /** across draws it as a mark across the columns, for what they are compared with. */
  across?: boolean;
}

/** Chart is one chart of a server's trends: what it draws, how, and in which group. */
export interface Chart {
  title: string;
  group: "DNS" | "API" | "Writes" | "Resources" | "Cluster";
  lines: Line[];
  /** columns draws what is counted, or happens now and then; a line is for what is always there. */
  columns?: boolean;
  /** of is the signal that counts what the lines were measured on, such as the queries behind a latency. */
  of?: string;
  /** enough is how many of those a point is drawn over at least (fold). */
  enough?: number;
  /** highest draws each point at the highest value it reached, where a mean would say little. */
  highest?: boolean;
  /** least is how far the axis reaches at least, so that differences too small to matter look it. */
  least?: number;
  /** mean is what the legend reads while no point is chosen, rather than the latest. */
  mean?: boolean;
  /** none is what the chart says where there was nothing to draw. */
  none?: string;
  /** leads is a signal a leader records too, so a step it holds and the line does not is one led in. */
  leads?: string;
}

/** enough is how many answers a share or a quantile is worth drawing over. */
export const enough = 100;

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
    columns: true,
    none: "No queries in this range.",
    lines: [
      { name: "dns.queries", label: "answered", tone: "mute", on: ["dns.dropped"] },
      { name: "dns.dropped", label: "dropped", tone: "crit" },
    ],
  },
  {
    title: "DNS answers that failed",
    group: "DNS",
    of: "dns.queries",
    enough,
    least: 50,
    none: "None in this range.",
    lines: [
      { name: "dns.nxdomain", label: "NXDOMAIN", tone: "ink" },
      { name: "dns.refused", label: "REFUSED", tone: "mute" },
      { name: "dns.servfail", label: "SERVFAIL", tone: "crit" },
    ],
  },
  {
    title: "DNS latency",
    group: "DNS",
    of: "dns.queries",
    enough,
    least: 1,
    none: "No queries in this range.",
    lines: [
      { name: "dns.p99", label: "p99", tone: "ink" },
      { name: "dns.p50", label: "median", tone: "mute" },
    ],
  },
  {
    title: "API requests",
    group: "API",
    columns: true,
    none: "No requests in this range.",
    lines: [
      { name: "api.requests", label: "all", tone: "mute" },
      { name: "api.4xx", label: "refused", tone: "ink", on: ["api.5xx"] },
      { name: "api.5xx", label: "failed", tone: "crit" },
    ],
  },
  {
    title: "API latency",
    group: "API",
    of: "api.requests",
    enough,
    least: 100,
    none: "No requests in this range.",
    lines: [
      { name: "api.p99", label: "p99", tone: "ink" },
      { name: "api.p50", label: "median", tone: "mute" },
    ],
  },
  {
    title: "Write latency",
    group: "Writes",
    columns: true,
    of: "write.rate",
    least: 20,
    none: "No writes on this server in this range.",
    lines: [
      { name: "write.p99", label: "p99", tone: "faint" },
      { name: "write.p50", label: "median", tone: "ink" },
    ],
  },
  {
    title: "Where a write's time goes",
    group: "Writes",
    columns: true,
    of: "write.rate",
    least: 20,
    none: "No writes on this server in this range.",
    lines: [
      { name: "write.queue", label: spentOn.queue, tone: "ink" },
      { name: "write.log", label: spentOn.log, tone: "mute", on: ["write.queue"] },
      { name: "write.work", label: spentOn.work, tone: "faint", on: ["write.queue", "write.log"] },
    ],
  },
  {
    title: "Oldest write under way",
    group: "Writes",
    columns: true,
    highest: true,
    least: 10,
    none: "None was under way for long.",
    lines: [{ name: "write.oldest", label: "so far", tone: "mute" }],
  },
  {
    title: "CPU",
    group: "Resources",
    least: 10,
    lines: [{ name: "process.cpu", label: "of one core", tone: "ink" }],
  },
  {
    title: "Memory",
    group: "Resources",
    least: 100 * 1024 ** 2,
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
    least: 500,
    none: "Led throughout this range, with nobody to hear from.",
    lines: [{ name: "cluster.contact", label: "since last heard", tone: "ink" }],
  },
  {
    title: "Entries not yet applied",
    group: "Cluster",
    columns: true,
    highest: true,
    least: 10,
    none: "None in this range.",
    lines: [{ name: "cluster.unapplied", label: "entries", tone: "mute" }],
  },
  {
    title: "Cluster log on disk",
    group: "Cluster",
    columns: true,
    highest: true,
    least: 20,
    none: "Nothing was written to it in this range.",
    lines: [{ name: "write.disk", label: "p99", tone: "mute" }],
  },
];

/** holds says whether any line of the charts has a value to draw over the range. */
export function holds(t: Trends | null, drawn: Chart[]): boolean {
  const names = new Set(drawn.flatMap((c) => c.lines.map((l) => l.name)));
  return (t?.series ?? []).some((s) => names.has(s.name) && latest(s) >= 0);
}

/** signalsOf is every signal a set of charts draws, and those they read beside them. */
export function signalsOf(drawn: Chart[]): string[] {
  const read = drawn.flatMap((c) => [...c.lines.map((l) => l.name), c.of, c.leads]);
  return [...new Set(read.filter((n): n is string => n !== undefined))];
}

/**
 * reading is the value a step or a point is drawn at: its mean, or for a step
 * of a quantile, which has no mean, the highest one it saw.
 */
export function reading(s: TrendSeries, i: number): number | null {
  return s.avg[i] ?? (s.peak ? s.max[i] : null) ?? null;
}

/** latest is the newest step that holds anything, or -1. */
export function latest(s: TrendSeries): number {
  for (let i = s.max.length - 1; i >= 0; i--) if (reading(s, i) !== null) return i;
  return -1;
}

/** packed is how many steps make a point: over a thousand of them, at the width of a chart, are a scribble. */
const packed: Record<TrendRange, number> = { "1h": 3, "1d": 10, "7d": 8, "30d": 24, "1y": 7 };

/** monday is a moment any point may start at, however long it is: the first Monday there was, in seconds. */
const monday = 4 * 86400;

/** measured is how many seconds a highest value was measured over. */
const measured = 10;

/**
 * fold draws the steps of a range together into the points of a chart, about
 * a hundred, each starting at a round time of the day here. A point holds the
 * mean of its steps, and the highest value they saw.
 *
 * A share or a quantile weighs by what it was measured on, and is drawn over
 * a hundred of those at least, taking in the steps before where a point has
 * too few: on a server asked a few times a minute, one wrong name is
 * otherwise a fifth of everything. A point nothing was recorded in stays empty.
 */
export function fold(t: Trends): Trends {
  const steps = t.series[0]?.max.length ?? 0;
  const size = packed[t.range];
  const from = Date.parse(t.from) / 1000;
  const midnight = monday + new Date(t.from).getTimezoneOffset() * 60;
  const early = ((Math.round((midnight - from) / t.step) % size) + size) % size;
  const points = Math.max(0, Math.ceil((steps - early) / size));
  const how = new Map(charts.flatMap((c) => c.lines.map((l) => [l.name, c] as const)));

  const series = t.series.map((s) => {
    const chart = how.get(s.name);
    const of = t.series.find((x) => x.name === chart?.of);
    const avg: (number | null)[] = [];
    const max: (number | null)[] = [];
    for (let p = 0; p < points; p++) {
      const start = early + p * size;
      const end = Math.min(steps, start + size);
      const [mid, top] = of ? weighed(s, of, t.step, start, end, chart?.enough ?? 0) : plain(s, start, end);
      avg.push(chart?.highest ? top : mid);
      max.push(top);
    }
    return { ...s, avg, max };
  });
  const begins = (p: number) => new Date((from + (early + p * size) * t.step) * 1000).toISOString();
  return { ...t, from: begins(0), to: begins(Math.max(0, points - 1)), step: size * t.step, series };
}

/** Point is a value and the highest beside it, or neither. */
type Point = [number, number] | [null, null];

/** plain is a point of a signal that stands for itself. The highest rate counts only where it was enough to be one. */
function plain(s: TrendSeries, start: number, end: number): Point {
  let sum = 0;
  let n = 0;
  let top = 0;
  for (let i = start; i < end; i++) {
    const v = reading(s, i);
    if (v === null) continue;
    sum += v;
    n++;
    const high = s.max[i] ?? v;
    if (s.unit !== "/s" || high * measured >= enough) top = Math.max(top, high);
  }
  return n === 0 ? [null, null] : [sum / n, Math.max(top, sum / n)];
}

/** Part is what one step brings to a point: its value, and how many it was measured on. */
interface Part {
  v: number;
  n: number;
}

/**
 * weighed is a point of a share or a quantile. Its steps go together into
 * groups of enough, each a share or a quantile of its own: the highest is the
 * highest of those, and the 99th percentile the middle one of them, because
 * the mean of quantiles is not a quantile. Without a number that is enough,
 * for the few writes there are, the slowest is the one worth seeing.
 */
function weighed(s: TrendSeries, of: TrendSeries, step: number, start: number, end: number, least: number): Point {
  let recorded = false;
  let group: Part[] = [];
  let count = 0;
  const groups: Part[][] = [];
  const add = (i: number) => {
    const n = (reading(of, i) ?? 0) * step;
    const v = reading(s, i);
    if (n === 0 || v === null) return;
    group.push({ v, n });
    count += n;
  };
  for (let i = start; i < end; i++) {
    recorded ||= reading(of, i) !== null;
    add(i);
    if (least > 0 && count >= least) {
      groups.push(group);
      group = [];
      count = 0;
    }
  }
  if (!recorded) return [null, null];
  if (groups.length > 0) {
    groups[groups.length - 1]!.push(...group);
  } else {
    for (let i = start - 1; i >= 0 && count < least; i--) add(i);
    for (let i = end; i < s.max.length && count < least; i++) add(i);
    if (group.length === 0) return [null, null];
    groups.push(group);
  }

  if (!s.peak) return [share(groups.flat()), Math.max(...groups.map(share))];
  if (s.name.endsWith(".p50")) {
    const middle = quantile(groups.flat(), 0.5);
    return [middle, middle];
  }
  const each = groups.map((g) => quantile(g, least > 0 ? 0.99 : 1));
  return [quantile(each.map((v) => ({ v, n: 1 })), 0.5), Math.max(...each)];
}

function share(parts: Part[]): number {
  const whole = parts.reduce((sum, p) => sum + p.n, 0);
  return parts.reduce((sum, p) => sum + p.v * p.n, 0) / whole;
}

/** quantile reads the parts as if each value had been measured as often as it counts for. */
function quantile(parts: Part[], q: number): number {
  const sorted = [...parts].sort((x, y) => x.v - y.v);
  let left = sorted.reduce((sum, p) => sum + p.n, 0) * q;
  return (sorted.find((p) => (left -= p.n) <= 1e-9) ?? sorted[sorted.length - 1]!).v;
}

/** led says whether a member led at step i: it recorded leads there, and nothing of s. */
export function led(s: TrendSeries, leads: TrendSeries | undefined, i: number): boolean {
  return leads !== undefined && reading(s, i) === null && reading(leads, i) !== null;
}

/** Summary is one series over its range. */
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
 * with three digits or so, and below one with two significant digits, so
 * that a small value does not read as none.
 */
export function value(v: number | null, unit: string): string {
  if (v === null) return "—";
  if (unit === "B" || unit === "B/s") return bytes(v) + (unit === "B/s" ? "/s" : "");
  if (Number.isInteger(v) || Math.abs(v) >= 100) return Math.round(v).toLocaleString("en");
  if (Math.abs(v) >= 10) return String(Math.round(v * 10) / 10);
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
  if (v === 0) return "0";
  if (unit === "B" || unit === "B/s") return bytes(v).replace(".0 ", " ");
  if (v >= 1e6) return `${trim(v / 1e6)}M`;
  if (v >= 1e3) return `${trim(v / 1e3)}k`;
  return trim(v);
}

function trim(v: number): string {
  return String(Number(v.toPrecision(3)));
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
 * ceiling is the top of an axis: the next number above the highest value
 * whose half is a round one too, and 1 when there is nothing to show. Bytes
 * step within their binary unit, so the top reads 50 MiB rather than 47.7.
 */
export function ceiling(top: number, unit = ""): number {
  if (!(top > 0)) return 1;
  if (unit === "B" || unit === "B/s") {
    const scale = 1024 ** Math.max(0, Math.min(4, Math.floor(Math.log(top) / Math.log(1024))));
    const within = ceiling(top / scale);
    return scale * (within >= 1000 ? 1024 : within);
  }
  const power = 10 ** Math.floor(Math.log10(top));
  for (const m of [1, 2, 3, 4, 5, 6, 8]) if (top <= m * power) return m * power;
  return 10 * power;
}

/** apart are the distances between the times an axis names: minutes in a day, days in a month, months in a year. */
const apart: Record<TrendRange, number[]> = {
  "1h": [10, 15, 30],
  "1d": [180, 360, 720],
  "7d": [1, 2],
  "30d": [1, 2, 7],
  "1y": [1, 2, 3, 6],
};

/** marks are the round times a range is read by, as close together as at most so many allow. */
export function marks(t: Trends, points: number, most: number): Date[] {
  const [from, to] = [at(t, 0), at(t, points)];
  let out: Date[] = [];
  for (const n of apart[t.range]) {
    out = [];
    const d = new Date(from);
    d.setHours(0, 0, 0, 0);
    if (t.range === "1y") d.setMonth(0, 1);
    else if (t.step > 600) d.setDate(d.getDate() - ((d.getDay() + 6) % 7));
    while (d <= to) {
      if (d >= from) out.push(new Date(d));
      if (t.range === "1y") d.setMonth(d.getMonth() + n);
      else if (t.step > 600) d.setDate(d.getDate() + n);
      else d.setMinutes(d.getMinutes() + n);
    }
    if (out.length <= most) break;
  }
  return out;
}

/** mark is a round time as an axis names it: the hour in a day, the day in a month, the month in a year. */
export function mark(d: Date, range: TrendRange): string {
  if (range === "1h" || range === "1d") {
    return d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
  }
  if (range !== "1y") return d.toLocaleDateString(undefined, { month: "short", day: "numeric" });
  return d.getMonth() === 0 ? String(d.getFullYear()) : d.toLocaleDateString(undefined, { month: "short" });
}

/** moment is when a point of a range starts, as precisely as the range is. */
export function moment(d: Date, range: TrendRange): string {
  if (range === "1h") {
    return d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit", second: "2-digit" });
  }
  if (range === "30d" || range === "1y") {
    // By its noon: a day of the server's may start an hour or more beside midnight here.
    const day = new Date(d.getTime() + 12 * 3600e3);
    if (range === "30d") return day.toLocaleDateString(undefined, { weekday: "short", month: "short", day: "numeric" });
    return `week of ${day.toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" })}`;
  }
  return d.toLocaleString(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });
}
