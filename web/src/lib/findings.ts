/**
 * What the servers found wrong in their own trends (D60).
 */

import { api } from "#lib/api/index.ts";
import type { ServerFinding, ServerFindings } from "#lib/api/index.ts";

export type { ServerFinding, ServerFindings };

/** loadFindings reads every member's findings of the last day, and those still open. */
export function loadFindings(): Promise<ServerFindings> {
  return api.get("/findings");
}

/** said is a finding as one line, after the member that found it where one is named. */
export function said(f: ServerFinding): string {
  return f.member ? `${f.member}: ${f.summary}` : f.summary;
}

/** open is the findings not over yet, the critical first, each kind newest first. */
export function open(all: ServerFinding[]): ServerFinding[] {
  const still = all.filter((f) => f.ended === null);
  return [...still.filter((f) => f.severity === "crit"), ...still.filter((f) => f.severity === "warn")];
}
