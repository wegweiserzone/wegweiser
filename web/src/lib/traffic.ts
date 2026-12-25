/**
 * Who asked for what, over the last day at most (D62).
 */

import { api } from "#lib/api/index.ts";
import type { QueryFlow, TopQueries } from "#lib/api/index.ts";

export type { TopQueries };

export type TrafficRange = TopQueries["range"];

export const ranges: TrafficRange[] = ["15m", "1h", "24h"];

/** reach is how many milliseconds each range goes back. */
const reach: Record<TrafficRange, number> = { "15m": 900e3, "1h": 3600e3, "24h": 86_400e3 };

/** loadTraffic reads the ten largest of each list, over every member. */
export function loadTraffic(range: TrafficRange): Promise<TopQueries> {
  return api.get("/queries/top", { query: { range, limit: 10 } });
}

/** share is a part of the total as a person reads it: never 0 % for something that is there. */
export function share(count: number, total: number): string {
  if (total === 0) return "0%";
  const s = (count / total) * 100;
  return s < 0.1 ? "<0.1%" : `${s < 10 ? s.toFixed(1) : s.toFixed(0)}%`;
}

/** live is the query stream, narrowed to what a row of the lists is about. */
export function live(to: { client?: string; name?: string; type?: string; rcode?: string }): string {
  return `/stream?${new URLSearchParams(Object.entries(to).filter(([, v]) => v))}`;
}

/** liveFlow is the query stream narrowed to one row of who asks what. */
export function liveFlow(f: QueryFlow): string {
  return live({ client: f.client, name: f.zone ?? undefined, type: f.type, rcode: f.outcome });
}

/**
 * askedAround is the traffic page over the shortest range that reaches back
 * to when, or nothing where no list goes back that far.
 */
export function askedAround(when: Date, now = new Date()): string | undefined {
  const back = now.getTime() - when.getTime();
  const range = ranges.find((r) => back < reach[r]);
  return range && `/traffic?range=${range}`;
}

/** late is the members that began counting after the range did, because they started since. */
export function late(t: TopQueries): { member: string | null; from: string }[] {
  // A range is rounded out to five minutes, so anything past its plain start is late.
  const start = new Date(t.to).getTime() - reach[t.range];
  return t.members.flatMap((m) =>
    m.from && new Date(m.from).getTime() > start ? [{ member: m.member, from: m.from }] : [],
  );
}
