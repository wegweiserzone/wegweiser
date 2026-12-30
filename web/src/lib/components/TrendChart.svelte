<script lang="ts">
  /**
   * Signals over one range of a server's trends, on one axis (D59).
   *
   * The line is the mean of each step and the pale band above it reaches to
   * the highest value the step saw, so a spike a mean would hide stays in
   * sight. A quantile is drawn at its highest, because it has no mean. A step
   * nothing was recorded in breaks the line rather than drawing zero; a step
   * with nothing to measure, where quiet was zero, is crossed by a dashed one.
   * A share is drawn over a minute where the steps are shorter, because one
   * failed answer among a few would otherwise read as a fifth of everything.
   *
   * The cursor is shared: every chart on a page shows the moment the pointer
   * or the arrow keys are on in any of them.
   */
  import type { TrendRange, Trends } from "#lib/trends.ts";
  import { at, bridges, ceiling, latest, led, moment, overAMinute, reading, summarise, tick, value } from "#lib/trends.ts";

  type Tone = "ink" | "mute" | "faint" | "crit";

  let {
    title,
    trends,
    lines,
    note,
    quiet,
    share = false,
    leads,
    cursor = $bindable(null),
  }: {
    title: string;
    trends: Trends | null;
    /** The signals drawn, by name, with the word the legend calls them and their colour. */
    lines: { name: string; label: string; tone: Tone }[];
    /** A number for the header that is not drawn, such as the disk left. */
    note?: string;
    /** The signal whose zero is a step with nothing to measure (Chart.quiet). */
    quiet?: string;
    /** The lines are shares of quiet (Chart.share). */
    share?: boolean;
    /** A signal a leader records too (Chart.leads). */
    leads?: string;
    /** The step under the cursor, shared between the charts of a page. */
    cursor?: number | null;
  } = $props();

  const stroke: Record<Tone, string> = {
    ink: "stroke-ink",
    mute: "stroke-ink-mute",
    faint: "stroke-ink-faint",
    crit: "stroke-crit",
  };
  const band: Record<Tone, string> = {
    ink: "fill-ink/10",
    mute: "fill-ink-mute/10",
    faint: "fill-ink-faint/10",
    crit: "fill-crit/10",
  };
  const dot: Record<Tone, string> = { ink: "fill-ink", mute: "fill-ink-mute", faint: "fill-ink-faint", crit: "fill-crit" };
  const key: Record<Tone, string> = { ink: "bg-ink", mute: "bg-ink-mute", faint: "bg-ink-faint", crit: "bg-crit" };

  /** Plot height and the band under it for the time axis, in pixels. */
  const high = 120;
  const axis = 18;

  let width = $state(0);

  const named = (name: string | undefined) => (name ? trends?.series.find((x) => x.name === name) : undefined);
  const weight = $derived(named(quiet));
  const leader = $derived(named(leads));
  /** minute says the shares are drawn over a minute rather than as each step recorded them. */
  const minute = $derived(Boolean(share && weight && trends && trends.step < 60));

  const drawn = $derived(
    lines.flatMap((l) => {
      const s = named(l.name);
      if (!s) return [];
      return [{ ...l, s: minute && weight && trends ? overAMinute(s, weight, trends.step) : s }];
    }),
  );
  const unit = $derived(drawn[0]?.s.unit ?? "");
  const steps = $derived(drawn[0]?.s.max.length ?? 0);
  const range = $derived<TrendRange>(trends?.range ?? "1h");

  const top = $derived(
    ceiling(
      Math.max(0, ...drawn.flatMap((d) => d.s.max.map((v, i) => v ?? reading(d.s, i) ?? 0))),
      unit,
    ),
  );
  const empty = $derived(drawn.every((d) => latest(d.s) < 0));
  /** ledThroughout is a member that led the whole range, and so has no contact to draw. */
  const ledThroughout = $derived(empty && leader !== undefined && latest(leader) >= 0);

  const x = (i: number) => (steps > 1 ? (i / (steps - 1)) * width : 0);
  const y = (v: number) => high - (v / top) * (high - 6);

  /** path is one line, broken where a step holds nothing; a lone step is a dot. */
  function path(value: (i: number) => number | null): string {
    let d = "";
    let open = false;
    for (let i = 0; i < steps; i++) {
      const v = value(i);
      if (v === null) {
        open = false;
        continue;
      }
      const next = i + 1 < steps ? value(i + 1) : null;
      d += open ? `L${x(i)},${y(v)}` : `M${x(i)},${y(v)}${next === null ? "l0.01,0" : ""}`;
      open = true;
    }
    return d;
  }

  /** area is the band between the mean and the highest value, one shape per unbroken run. */
  function area(s: Trends["series"][number]): string {
    let d = "";
    let run: number[] = [];
    const close = () => {
      if (run.length > 1) {
        d += `M${run.map((i) => `${x(i)},${y(s.max[i] as number)}`).join("L")}`;
        d += `L${[...run].reverse().map((i) => `${x(i)},${y(s.avg[i] as number)}`).join("L")}Z`;
      }
      run = [];
    };
    for (let i = 0; i < steps; i++) {
      if (s.avg[i] != null && s.max[i] != null) run.push(i);
      else close();
    }
    close();
    return d;
  }

  const shapes = $derived(
    width > 0
      ? drawn.map((d) => ({
          ...d,
          line: path((i) => reading(d.s, i)),
          band: d.s.peak ? "" : area(d.s),
          bridge: bridges(d.s, weight)
            .map(([a, b]) => `M${x(a)},${y(reading(d.s, a) ?? 0)}L${x(b)},${y(reading(d.s, b) ?? 0)}`)
            .join(""),
        }))
      : [],
  );

  const ticks = $derived(
    steps > 1 && trends ? [0, 1 / 3, 2 / 3, 1].map((f) => Math.round(f * (steps - 1))) : [],
  );

  /**
   * readout is the step the legend reads: the cursor's, or each series'
   * latest. Beside a signal a leader records too, the latest is the newest
   * step of either, so a member that leads now is not read at its last contact.
   */
  const readout = $derived(
    drawn.map((d) => {
      const i = cursor ?? Math.max(latest(d.s), leader ? latest(leader) : -1);
      const ok = i >= 0 && i < steps;
      return { ...d, v: ok ? reading(d.s, i) : null, leading: ok && led(d.s, leader, i) };
    }),
  );

  function point(e: PointerEvent) {
    if (steps < 2) return;
    const box = (e.currentTarget as Element).getBoundingClientRect();
    cursor = Math.max(0, Math.min(steps - 1, Math.round(((e.clientX - box.left) / box.width) * (steps - 1))));
  }

  function keys(e: KeyboardEvent) {
    if (steps < 2) return;
    const here = cursor ?? steps - 1;
    const page = Math.max(1, Math.round(steps / 10));
    const to: Record<string, number> = {
      ArrowLeft: here - 1,
      ArrowRight: here + 1,
      PageUp: here - page,
      PageDown: here + page,
      Home: 0,
      End: steps - 1,
    };
    const next = to[e.key];
    if (e.key === "Escape") {
      cursor = null;
    } else if (next !== undefined) {
      cursor = Math.max(0, Math.min(steps - 1, next));
    } else {
      return;
    }
    e.preventDefault();
  }
</script>

<!-- A subgrid, so that a legend which wraps lowers the plots beside it too. -->
<section class="row-span-3 grid min-w-0 grid-cols-1 grid-rows-subgrid gap-y-2" aria-label={title}>
  <div class="flex flex-wrap items-baseline gap-x-4 gap-y-1">
    <h3 class="text-sm font-medium text-ink">{title}</h3>
    {#if unit && unit !== "B"}<span class="num -ml-2.5 text-xs text-ink-faint">{unit}</span>{/if}
    {#each readout as r (r.name)}
      <span class="flex items-baseline gap-1.5 text-sm">
        {#if r.leading}
          <span class="text-ink-faint" title="The leader has nobody to hear from">Is the leader</span>
        {:else}
          {#if drawn.length > 1}
            <span class="inline-block h-0.5 w-3 self-center rounded-full {key[r.tone]}" aria-hidden="true"></span>
          {/if}
          <span class="num text-ink">{value(r.v, unit)}</span>
          <span class="text-ink-mute">{r.label}</span>
        {/if}
      </span>
    {/each}
    {#if minute}<span class="text-xs text-ink-faint">each over the minute before</span>{/if}
    {#if note}<span class="num ml-auto text-sm text-ink-mute">{note}</span>{/if}
  </div>

  <div class="relative" bind:clientWidth={width}>
    <svg
      class="block w-full overflow-visible outline-none focus-visible:ring-2 focus-visible:ring-signal
             focus-visible:ring-offset-4 focus-visible:ring-offset-surface"
      height={high + axis}
      role="slider"
      tabindex="0"
      aria-label="{title} over the last {range}"
      aria-valuemin={0}
      aria-valuemax={Math.max(0, steps - 1)}
      aria-valuenow={cursor ?? Math.max(0, steps - 1)}
      aria-valuetext={trends && steps > 0
        ? `${moment(at(trends, cursor ?? steps - 1), range, true)}: ` +
          readout.map((r) => (r.leading ? "Is the leader" : `${value(r.v, unit)} ${r.label}`)).join(", ")
        : "nothing recorded yet"}
      onpointermove={point}
      onpointerleave={() => (cursor = null)}
      onkeydown={keys}
      onblur={() => (cursor = null)}
    >
      {#each [0, 0.5, 1] as f (f)}
        <line x1="0" x2={width} y1={y(f * top)} y2={y(f * top)} class="stroke-line-soft" stroke-width="1" />
      {/each}
      <text x={width} y={y(top) - 3} text-anchor="end" class="num fill-ink-faint text-2xs">
        {tick(top, unit)}
      </text>

      {#each shapes as s (s.name)}
        {#if s.band}<path d={s.band} class={band[s.tone]} />{/if}
        {#if s.bridge}
          <path d={s.bridge} class="fill-none {stroke[s.tone]}" stroke-width="1" stroke-dasharray="2 3" opacity="0.6" />
        {/if}
        <path
          d={s.line}
          class="fill-none {stroke[s.tone]}"
          stroke-width="2"
          stroke-linejoin="round"
          stroke-linecap="round"
        />
      {/each}

      {#if trends}
        {#each ticks as i, n (i)}
          <text
            x={x(i)}
            y={high + 13}
            text-anchor={n === 0 ? "start" : n === ticks.length - 1 ? "end" : "middle"}
            class="num fill-ink-faint text-2xs"
          >
            {moment(at(trends, i), range)}
          </text>
        {/each}
      {/if}

      {#if cursor !== null && cursor < steps}
        <line x1={x(cursor)} x2={x(cursor)} y1="0" y2={high} class="stroke-ink-faint" stroke-width="1" />
        {#each readout as r (r.name)}
          {#if r.v !== null}
            <circle cx={x(cursor)} cy={y(r.v)} r="4" class="{dot[r.tone]} stroke-surface" stroke-width="2" />
          {/if}
        {/each}
      {/if}
    </svg>

    {#if ledThroughout}
      <p class="pointer-events-none absolute inset-x-0 top-8 text-center text-sm text-ink-faint">
        Led throughout this range, with nobody to hear from.
      </p>
    {:else if empty}
      <p class="pointer-events-none absolute inset-x-0 top-8 text-center text-sm text-ink-faint">
        Nothing recorded in this range yet.
      </p>
    {/if}
  </div>

  <details class="text-sm">
    <summary class="cursor-pointer text-ink-faint hover:text-ink">As a table</summary>
    <table class="num mt-1.5 w-full text-left">
      <thead class="text-ink-faint">
        <tr>
          <th class="py-0.5 font-normal">signal</th>
          <th class="py-0.5 text-right font-normal">lowest</th>
          <th class="py-0.5 text-right font-normal">mean</th>
          <th class="py-0.5 text-right font-normal">highest</th>
          <th class="py-0.5 text-right font-normal">latest</th>
        </tr>
      </thead>
      <tbody>
        {#each drawn as d (d.name)}
          {@const s = summarise(d.s)}
          <tr>
            <td class="py-0.5">{d.label}</td>
            <td class="py-0.5 text-right">{value(s.min, unit)}</td>
            <td class="py-0.5 text-right">{value(s.avg, unit)}</td>
            <td class="py-0.5 text-right">{value(s.max, unit)}</td>
            <td class="py-0.5 text-right">{value(s.last, unit)}</td>
          </tr>
        {/each}
      </tbody>
    </table>
  </details>
</section>
