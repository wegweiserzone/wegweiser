<script lang="ts">
  /**
   * Signals over one range of a server's trends, on one axis (D59).
   *
   * The line is the mean of each step and the pale band above it reaches to
   * the highest value the step saw, so a spike a mean would hide stays in
   * sight. A quantile is drawn at its highest, because it has no mean. A step
   * nothing was recorded in breaks the line rather than drawing zero.
   *
   * The cursor is shared: every chart on a page shows the moment the pointer
   * or the arrow keys are on in any of them.
   */
  import type { TrendRange, Trends } from "#lib/trends.ts";
  import { at, ceiling, latest, moment, reading, summarise, tick, value } from "#lib/trends.ts";

  type Tone = "ink" | "mute" | "crit";

  let {
    title,
    trends,
    lines,
    note,
    cursor = $bindable(null),
  }: {
    title: string;
    trends: Trends | null;
    /** The signals drawn, by name, with the word the legend calls them and their colour. */
    lines: { name: string; label: string; tone: Tone }[];
    /** A number for the header that is not drawn, such as the disk left. */
    note?: string;
    /** The step under the cursor, shared between the charts of a page. */
    cursor?: number | null;
  } = $props();

  const stroke: Record<Tone, string> = { ink: "stroke-ink", mute: "stroke-ink-mute", crit: "stroke-crit" };
  const band: Record<Tone, string> = { ink: "fill-ink/10", mute: "fill-ink-mute/10", crit: "fill-crit/10" };
  const dot: Record<Tone, string> = { ink: "fill-ink", mute: "fill-ink-mute", crit: "fill-crit" };
  const key: Record<Tone, string> = { ink: "bg-ink", mute: "bg-ink-mute", crit: "bg-crit" };

  /** Plot height and the band under it for the time axis, in pixels. */
  const high = 96;
  const axis = 18;

  let width = $state(0);

  const drawn = $derived(
    lines.flatMap((l) => {
      const s = trends?.series.find((x) => x.name === l.name);
      return s ? [{ ...l, s }] : [];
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
      ? drawn.map((d) => ({ ...d, line: path((i) => reading(d.s, i)), band: d.s.peak ? "" : area(d.s) }))
      : [],
  );

  const ticks = $derived(
    steps > 1 && trends ? [0, 1 / 3, 2 / 3, 1].map((f) => Math.round(f * (steps - 1))) : [],
  );

  /** shown is the step the legend reads: the cursor's, or each series' latest. */
  const readout = $derived(
    drawn.map((d) => {
      const i = cursor ?? latest(d.s);
      return { ...d, v: i >= 0 && i < steps ? reading(d.s, i) : null };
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
    <h3 class="sign text-[11px] text-ink-faint">{title}</h3>
    {#if unit && unit !== "B"}<span class="num -ml-2.5 text-[11px] text-ink-faint">{unit}</span>{/if}
    {#each readout as r (r.name)}
      <span class="flex items-baseline gap-1.5 text-[12px]">
        {#if drawn.length > 1}
          <span class="inline-block h-0.5 w-3 self-center rounded-full {key[r.tone]}" aria-hidden="true"></span>
        {/if}
        <span class="num text-ink">{value(r.v, unit)}</span>
        <span class="text-ink-mute">{r.label}</span>
      </span>
    {/each}
    {#if note}<span class="num ml-auto text-[12px] text-ink-mute">{note}</span>{/if}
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
          readout.map((r) => `${value(r.v, unit)} ${r.label}`).join(", ")
        : "nothing recorded yet"}
      onpointermove={point}
      onpointerleave={() => (cursor = null)}
      onkeydown={keys}
      onblur={() => (cursor = null)}
    >
      {#each [0, 0.5, 1] as f (f)}
        <line x1="0" x2={width} y1={y(f * top)} y2={y(f * top)} class="stroke-line-soft" stroke-width="1" />
      {/each}
      <text x={width} y={y(top) - 3} text-anchor="end" class="num fill-ink-faint text-[10px]">
        {tick(top, unit)}
      </text>

      {#each shapes as s (s.name)}
        {#if s.band}<path d={s.band} class={band[s.tone]} />{/if}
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
            class="num fill-ink-faint text-[10px]"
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

    {#if empty}
      <p class="pointer-events-none absolute inset-x-0 top-8 text-center text-[12px] text-ink-faint">
        Nothing recorded in this range yet.
      </p>
    {/if}
  </div>

  <details class="text-[12px]">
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
