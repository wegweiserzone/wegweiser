/**
 * What the servers did over a number of whole days (D66).
 */

import { api } from "#lib/api/index.ts";
import type { Report, ReportPeriod } from "#lib/api/index.ts";
import { summarise } from "#lib/trends.ts";
import type { Trends, TrendSeries } from "#lib/trends.ts";

export type { Report, ReportPeriod };
export type ReportRange = Report["range"];

export const ranges: ReportRange[] = ["7d", "30d", "1y"];

/** long is each range as a sentence names it. */
export const long: Record<ReportRange, string> = { "7d": "7 days", "30d": "30 days", "1y": "365 days" };

export function loadReport(range: ReportRange): Promise<Report> {
  return api.get("/report", { query: { range } });
}

/**
 * queriesADay is the queries of a report as a chart draws them: a point a day,
 * and in a year one a week, at the mean of its days. Each point before is
 * the same weekday, and in a year the same week; thirty days shift the
 * weekdays, so beside those it is the mean. The report's days are those of
 * UTC, and start at midnight here so that they keep their dates.
 */
export function queriesADay(r: Report): Trends {
  const span = r.range === "1y" ? 7 : 1;
  const points = Math.floor(r.period.days.length / span);
  // A year is a day more than its weeks, and the oldest week takes it.
  const spare = r.period.days.length - points * span;
  const series = (name: string, p: ReportPeriod): TrendSeries => {
    const means = Array.from({ length: points }, (_, i) => {
      const there = p.days.slice(i && spare + i * span, spare + (i + 1) * span).filter((d) => d.recorded > 0);
      return there.length > 0 ? there.reduce((sum, d) => sum + d.queries, 0) / there.length : null;
    });
    return { name, unit: "", peak: false, avg: means, max: means };
  };
  const before = r.before && series("before", r.before);
  if (before && r.range === "30d") before.avg = before.max = before.avg.map(() => summarise(before).avg);
  const step = span * 86_400;
  const from = new Date(`${r.period.days[spare]!.day}T00:00`);
  return {
    range: r.range === "1y" ? "1y" : "30d",
    step,
    from: from.toISOString(),
    to: new Date(from.getTime() + (points - 1) * step * 1000).toISOString(),
    series: [series("now", r.period), ...(before ? [before] : [])],
  };
}

/** changed is how much more there was of something than before, or less. */
export function changed(now: number, before: number): string {
  if (now === before) return "same";
  if (before === 0) return "—";
  if (now / before >= 10) return `${Math.round(now / before).toLocaleString("en")}×`;
  const by = Math.round((now / before - 1) * 100);
  return by === 0 ? "same" : `${by > 0 ? "+" : "−"}${Math.abs(by)}%`;
}

/** lasted is a time added up, to the minute. */
export function lasted(seconds: number): string {
  const minutes = Math.floor(seconds / 60);
  if (minutes < 1) return "under a minute";
  if (minutes < 60) return `${minutes} min`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours} h ${minutes % 60} min`;
  return `${Math.floor(hours / 24)} d ${hours % 24} h`;
}
