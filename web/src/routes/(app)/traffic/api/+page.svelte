<script lang="ts">
  /**
   * Who calls the API, and how it goes: the lists every member keeps for a
   * day, added up (D63). The page a finding about the API leads to.
   */
  import { page } from "$app/state";
  import { ApiError } from "#lib/api/index.ts";
  import type { ApiRequest, TopRequests, WriteSpent } from "#lib/api/index.ts";
  import { exact } from "#lib/format.ts";
  import { session } from "#lib/session.svelte.ts";
  import { late, loadRequests, rangeIn, through } from "#lib/traffic.ts";
  import type { TrafficRange } from "#lib/traffic.ts";
  import { millis, spentOn } from "#lib/trends.ts";
  import Chip from "#lib/components/Chip.svelte";
  import Empty from "#lib/components/Empty.svelte";
  import Notice from "#lib/components/Notice.svelte";
  import Table from "#lib/components/Table.svelte";
  import type { Column } from "#lib/components/Table.svelte";
  import TrafficBar from "#lib/components/TrafficBar.svelte";

  let range = $state<TrafficRange>(rangeIn(page.url));
  let top = $state<TopRequests | null>(null);
  let trouble = $state<string | null>(null);

  const allowed = $derived(session.can("admin"));

  async function load() {
    const wanted = range;
    try {
      const got = await loadRequests(wanted);
      // An answer for a range somebody has since moved away from is not shown.
      if (wanted !== range) return;
      top = got;
      trouble = null;
    } catch (err) {
      trouble = err instanceof ApiError ? (err.detail ?? err.title) : "The lists could not be read.";
    }
  }

  // Reading them needs the admin scope, so a session without it asks for nothing.
  $effect(() => {
    void range;
    if (!allowed) return;
    load();
    const ticking = setInterval(() => {
      if (!document.hidden) load();
    }, 10_000);
    return () => clearInterval(ticking);
  });

  const missing = $derived((top?.members ?? []).filter((m) => m.trouble));
  const since = $derived(top ? late(top) : []);
  const clustered = $derived((top?.members.length ?? 0) > 1);

  const routeColumns: Column[] = [
    { label: "Route" },
    { label: "Requests", align: "right" },
    { label: "Refused", align: "right", narrow: false },
    { label: "Failed", align: "right" },
    { label: "Mean", align: "right", narrow: false },
    { label: "Slowest", align: "right" },
  ];
  const callerColumns: Column[] = [
    { label: "Caller" },
    { label: "Through" },
    { label: "Requests", align: "right" },
    { label: "Refused", align: "right", narrow: false },
    { label: "Failed", align: "right" },
  ];
  const requestColumns = $derived<Column[]>([
    { label: "When" },
    { label: "Route" },
    { label: "Caller", narrow: false },
    ...(clustered ? [{ label: "Server", narrow: false as const }] : []),
    { label: "Status" },
    { label: "Took", align: "right" },
  ]);
  const addressColumns: Column[] = [
    { label: "Address" },
    { label: "Rejected", align: "right" },
    { label: "Blocked", align: "right" },
    { label: "Last", align: "right" },
  ];

  const number = (n: number) => n.toLocaleString("en");
  /** took is a duration in a column, where "under 1 ms" would be the widest thing in it. */
  const took = (ms: number) => (ms < 1 ? "<1 ms" : millis(ms));

  /** rest has a route take what the other columns leave, so that the last one is never cut off. */
  const rest = "w-full max-w-0 min-w-[18ch] truncate";

  /** parts are what the time of a write went on, the largest first. */
  function parts(s: WriteSpent): string[] {
    const each: [number, string][] = [
      [s.queueMs, spentOn.queue],
      [s.logMs, spentOn.log],
      [s.workMs, spentOn.work],
    ];
    return each.sort((a, b) => b[0] - a[0]).map(([ms, on]) => `${took(ms)} ${on}`);
  }
</script>

<svelte:head><title>API traffic — Wegweiser</title></svelte:head>

<TrafficBar bind:range />

{#snippet amount(n: number, tone: string)}
  <td class="num px-3 py-1.5 text-right text-sm last:pr-5 {n > 0 ? tone : 'text-ink-faint'}">{number(n)}</td>
{/snippet}

{#snippet route(method: string, path: string)}
  <span class="text-ink-mute">{method}</span>
  {path}
{/snippet}

{#snippet caller(name: string | null)}
  {#if name}{name}{:else}<span class="text-ink-mute">No credential</span>{/if}
{/snippet}

<!-- The time alone: the lists reach back a day, so it names one moment. -->
{#snippet moment(at: string, place: string)}
  <td class="num text-sm whitespace-nowrap text-ink-mute {place}" title={exact(at)}>{exact(at).slice(11)}</td>
{/snippet}

{#snippet requests(list: ApiRequest[])}
  <Table columns={requestColumns} items={list} key={(r) => `${r.at} ${r.member} ${r.method} ${r.path}`}>
    {#snippet row(r)}
      {@render moment(r.at, "py-1.5 pr-3 pl-5")}
      <td class="num {rest} px-3 py-1.5 text-sm" title="{r.method} {r.path}">
        {@render route(r.method, r.path)}
        {#if r.spent}
          <span class="block text-xs text-ink-mute" title={parts(r.spent).join(", ")}>{parts(r.spent)[0]}</span>
        {/if}
      </td>
      <td class="max-w-[18ch] truncate px-3 py-1.5 text-sm" title={r.caller}>{@render caller(r.caller)}</td>
      {#if clustered}<td class="num px-3 py-1.5 text-sm">{r.member}</td>{/if}
      <td class="px-3 py-1.5">
        <Chip tone={r.status >= 500 ? "crit" : r.status >= 400 ? "warn" : "neutral"}>{r.status}</Chip>
      </td>
      <td class="num py-1.5 pr-5 pl-3 text-right text-sm whitespace-nowrap">{took(r.ms)}</td>
    {/snippet}
  </Table>
{/snippet}

<div class="flex flex-1 flex-col gap-8 overflow-auto px-5 py-5">
  {#if !allowed}
    <Notice tone="warn" title="This session may not see who calls the API">
      The lists name tokens and the addresses that failed to sign in, so reading them needs the
      admin scope.
    </Notice>
  {/if}
  {#if trouble}
    <Notice tone="warn" title="The lists could not be read">{trouble}</Notice>
  {/if}
  {#if missing.length > 0}
    <Notice tone="warn" title="Not every server is in these lists">
      {#each missing as m (m.member)}
        <span class="block"><span class="num">{m.member}</span>: {m.trouble}</span>
      {/each}
    </Notice>
  {/if}

  {#if top && top.total === 0}
    <div class="py-12">
      <Empty title="Nobody has called">
        No request has arrived in this range. The lists are kept for a day and in memory alone, so a
        restart empties them.
      </Empty>
    </div>
  {:else if top}
    <div class="flex flex-col gap-1 {top.range === range ? '' : 'opacity-60'}">
      <p class="text-md text-ink">
        <span class="num">{number(top.total)}</span> requests{clustered ? " to every server together" : ""},
        <span class="num">{number(top.refused)}</span> refused and
        <span class="num {top.failed > 0 ? 'text-crit' : ''}">{number(top.failed)}</span> failed.
      </p>
      {#if since.length > 0}
        <p class="text-sm text-ink-mute">
          A start empties the lists, so they begin at
          {#each since as s, i (s.member)}{i > 0 ? ", " : ""}<span class="num"
              >{exact(s.from)}{s.member ? ` on ${s.member}` : ""}</span
            >{/each}.
        </p>
      {/if}
    </div>

    <!-- The tables reach into the gap by as much as their first and last cells are padded. -->
    <div
      class="grid gap-x-10 gap-y-9 transition-opacity xl:grid-cols-2 {top.range === range ? '' : 'opacity-60'}"
    >
      <div class="flex min-w-0 flex-col gap-9">
        <section class="flex min-w-0 flex-col gap-1.5" aria-labelledby="routes">
          <h2 id="routes" class="sign text-xs text-ink-mute">Routes</h2>
          <div class="-mx-5 overflow-x-auto">
            <Table columns={routeColumns} items={top.routes} key={(r) => `${r.method} ${r.path}`}>
              {#snippet row(r)}
                <td class="num {rest} py-1.5 pr-3 pl-5 text-sm" title="{r.method} {r.path}">
                  {@render route(r.method, r.path)}
                </td>
                {@render amount(r.count, "text-ink")}
                {@render amount(r.refused, "text-warn")}
                {@render amount(r.failed, "text-crit")}
                <td class="num px-3 py-1.5 text-right text-sm whitespace-nowrap">{r.timed ? took(r.meanMs) : "—"}</td>
                <td class="num py-1.5 pr-5 pl-3 text-right text-sm whitespace-nowrap">
                  {r.timed ? took(r.slowestMs) : "—"}
                </td>
              {/snippet}
            </Table>
          </div>
        </section>

        <section class="flex min-w-0 flex-col gap-1.5" aria-labelledby="slowest">
          <h2 id="slowest" class="sign text-xs text-ink-mute">Slowest requests</h2>
          <div class="-mx-5 overflow-x-auto">{@render requests(top.slowest)}</div>
        </section>
      </div>
      <div class="flex min-w-0 flex-col gap-9">
        <section class="flex min-w-0 flex-col gap-1.5" aria-labelledby="callers">
          <h2 id="callers" class="sign text-xs text-ink-mute">Callers</h2>
          <div class="-mx-5 overflow-x-auto">
            <Table columns={callerColumns} items={top.callers} key={(c) => `${c.via} ${c.name}`}>
              {#snippet row(c)}
                <td class="max-w-[28ch] truncate py-1.5 pr-3 pl-5" title={c.name}>{@render caller(c.name)}</td>
                <td class="px-3 py-1.5 text-sm whitespace-nowrap text-ink-mute">{through[c.via]}</td>
                {@render amount(c.count, "text-ink")}
                {@render amount(c.refused, "text-warn")}
                {@render amount(c.failed, "text-crit")}
              {/snippet}
            </Table>
          </div>
        </section>

        <section class="flex min-w-0 flex-col gap-1.5" aria-labelledby="sign-ins">
          <h2 id="sign-ins" class="sign text-xs text-ink-mute">Failed sign-ins</h2>
          {#if top.addresses.length > 0}
            <div class="-mx-5 overflow-x-auto">
              <Table columns={addressColumns} items={top.addresses} key={(a) => a.address}>
                {#snippet row(a)}
                  <td class="num py-1.5 pr-3 pl-5 text-sm">{a.address}</td>
                  {@render amount(a.rejected, "text-ink")}
                  {@render amount(a.blocked, "text-warn")}
                  {@render moment(a.last, "py-1.5 pr-5 pl-3 text-right")}
                {/snippet}
              </Table>
            </div>
            <p class="max-w-[72ch] text-sm text-ink-mute">
              Rejected is a token or a password that did not fit. An address with too many of those is
              blocked: it is turned away unread until it slows down.
            </p>
          {:else}
            <p class="text-base text-ink-mute">Nobody failed to sign in.</p>
          {/if}
        </section>

        <section class="flex min-w-0 flex-col gap-1.5" aria-labelledby="failures">
          <h2 id="failures" class="sign text-xs text-ink-mute">Last failures</h2>
          {#if top.failures.length > 0}
            <div class="-mx-5 overflow-x-auto">{@render requests(top.failures)}</div>
            <p class="text-sm text-ink-mute">The server's log says what was behind a 500.</p>
          {:else}
            <p class="text-base text-ink-mute">No request failed.</p>
          {/if}
        </section>
      </div>
    </div>
  {/if}
</div>
