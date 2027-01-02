<script lang="ts">
  /**
   * Signals over one range of a server's trends, on one axis (D59).
   *
   * What is always there is a line, and what is counted or happens now and
   * then is columns, so that a quiet hour looks quiet instead of like a zigzag.
   * Both are drawn at the mean of each point, and the pale part above reaches
   * to the highest value it saw, so a spike a mean would hide stays in sight.
   * A point nothing was recorded in stays empty rather than reading as zero.
   *
   * The cursor is shared: every chart on a page shows the moment the pointer
   * or the arrow keys are on in any of them.
   */
  import type { Chart, Tone, TrendRange, Trends, TrendSeries } from "#lib/trends.ts";
  import { at, ceiling, enough, latest, led, mark, marks, moment, reading, summarise, tick, value } from "#lib/trends.ts";

  let {
    chart,
    trends,
    note,
    cursor = $bindable(null),
  }: {
    chart: Chart;
    trends: Trends | null;
    /** A number for the header that is not drawn, such as the disk left. */
    note?: string;
    /** The point under the cursor, shared between the charts of a page. */
    cursor?: number | null;
  } = $props();

  const stroke: Record<Tone, string> = {
    ink: "stroke-ink",
    mute: "stroke-ink-mute",
    faint: "stroke-ink-faint",
    crit: "stroke-crit",
  };
  const pale: Record<Tone, string> = {
    ink: "fill-ink/15",
    mute: "fill-ink-mute/25",
    faint: "fill-ink-faint/25",
    crit: "fill-crit/25",
  };
  const dot: Record<Tone, string> = { ink: "fill-ink", mute: "fill-ink-mute", faint: "fill-ink-faint", crit: "fill-crit" };
  const key: Record<Tone, string> = { ink: "bg-ink", mute: "bg-ink-mute", faint: "bg-ink-faint", crit: "bg-crit" };
  /** A column is a surface rather than a line, so it carries less of its colour. */
  const fill: Record<Tone, string> = {
    ink: "fill-ink/85",
    mute: "fill-ink-mute/70",
    faint: "fill-ink-faint/60",
    crit: "fill-crit",
  };
  const patch: Record<Tone, string> = { ink: "bg-ink/85", mute: "bg-ink-mute/70", faint: "bg-ink-faint/60", crit: "bg-crit" };

  /** Plot height, the band under it for the times, and the margin beside it for the values, in pixels. */
  const high = 120;
  const axis = 18;
  const margin = 54;

  let full = $state(0);
  const width = $derived(Math.max(0, full - margin));

  const named = (name: string | undefined) => (name ? trends?.series.find((x) => x.name === name) : undefined);
  const of = $derived(named(chart.of));
  const leader = $derived(named(chart.leads));
  const points = $derived(trends?.series[0]?.max.length ?? 0);
  const range = $derived<TrendRange>(trends?.range ?? "1h");

  const found = $derived(
    chart.lines.flatMap((l) => {
      const s = named(l.name);
      return s ? [{ ...l, s }] : [];
    }),
  );
  const most = $derived(Math.max(0, ...found.flatMap((d) => d.s.max.map((v) => v ?? 0))));
  /** slow is a rate that never reaches one a second, which reads better as so many a minute. */
  const slow = $derived(found[0]?.s.unit === "/s" && most < 1);
  const unit = $derived(slow ? "/min" : (found[0]?.s.unit ?? ""));
  const drawn = $derived(slow ? found.map((d) => ({ ...d, s: minutely(d.s) })) : found);

  function minutely(s: TrendSeries): TrendSeries {
    const times = (v: number | null) => (v === null ? null : v * 60);
    return { ...s, avg: s.avg.map(times), max: s.max.map(times) };
  }

  /** foot is where a line's column stands at point i: on top of those it is stacked on. */
  function foot(on: string[] | undefined, i: number): number {
    return drawn.reduce((sum, d) => (on?.includes(d.name) ? sum + (reading(d.s, i) ?? 0) : sum), 0);
  }

  const top = $derived(
    ceiling(Math.max(chart.least ?? 0, ...drawn.flatMap((d) => d.s.max.map((v, i) => (v ?? 0) + foot(d.on, i)))), unit),
  );
  const empty = $derived(drawn.every((d) => latest(d.s) < 0));

  /** missing is what stands in the plot where nothing does. */
  const missing = $derived.by(() => {
    if (most > 0) return null;
    const recorded = (chart.leads ? [leader] : (trends?.series ?? [])).some((s) => s && latest(s) >= 0);
    return recorded && chart.none ? chart.none : empty ? "Nothing recorded in this range yet." : null;
  });

  /** over says how many answers a point is drawn over, where some have too few of their own. */
  const over = $derived.by(() => {
    if (!of || !trends || !chart.enough || empty) return null;
    const counts = of.avg.map((v) => (v === null ? null : v * trends.step));
    if (counts.reduce<number>((sum, n) => sum + (n ?? 0), 0) < enough) return `over fewer than ${enough} answers`;
    // The newest point is still filling up, and would say so for a moment on any server.
    return counts.slice(0, -1).some((n) => n !== null && n < enough) ? `over the last ${enough} answers` : null;
  });

  const pitch = $derived(points > 0 ? width / points : 0);
  const x = (i: number) => (i + 0.5) * pitch;
  const y = (v: number) => high - (v / top) * (high - 6);

  /**
   * path is one line, broken where a point holds nothing; a lone point is a
   * dash. Along zero there is nothing to draw: the axis is there already.
   */
  function path(s: TrendSeries): string {
    let d = "";
    let open = false;
    const above = (i: number) => (reading(s, i) ?? 0) > 0;
    for (let i = 0; i < points; i++) {
      const v = reading(s, i);
      if (v === null || !(above(i - 1) || above(i) || above(i + 1))) {
        open = false;
        continue;
      }
      const lone = !open && (i + 1 >= points || reading(s, i + 1) === null);
      d += open ? `L${x(i)},${y(v)}` : lone ? `M${x(i) - 3},${y(v)}h6` : `M${x(i)},${y(v)}`;
      open = true;
    }
    return d;
  }

  /** area is the band between the mean and the highest value, one shape per unbroken run. */
  function area(s: TrendSeries): string {
    let d = "";
    let run: number[] = [];
    const close = () => {
      if (run.length > 1) {
        d += `M${run.map((i) => `${x(i)},${y(s.max[i] as number)}`).join("L")}`;
        d += `L${run.reverse().map((i) => `${x(i)},${y(s.avg[i] as number)}`).join("L")}Z`;
      }
      run = [];
    };
    for (let i = 0; i < points; i++) {
      if (s.avg[i] != null && s.max[i] != null) run.push(i);
      else close();
    }
    close();
    return d;
  }

  /** columns are one shape for all points, each from a value up to another; one above none always shows. */
  function columns(tone: Tone, from: (i: number) => number, to: (i: number) => number): string {
    const wide = Math.max(3, Math.min(48, pitch >= 4 ? pitch - 1 : pitch));
    let out = "";
    for (let i = 0; i < points; i++) {
      const [low, up] = [from(i), to(i)];
      if (up <= low) continue;
      const tall = Math.max(tone === "crit" ? 2 : 1, y(low) - y(up));
      out += `M${x(i) - wide / 2},${y(low)}h${wide}v${-tall}h${-wide}Z`;
    }
    return out;
  }

  /** levels is a mark at the value of each point, a little wider than its column. */
  function levels(s: TrendSeries): string {
    const wide = Math.min(64, pitch);
    return s.max.map((v, i) => (v ? `M${x(i) - wide / 2},${y(v)}h${wide}` : "")).join("");
  }

  const shapes = $derived(
    width > 0
      ? drawn.map((d) => {
          if (!chart.columns) return { ...d, line: path(d.s), band: area(d.s) };
          const low = (i: number) => foot(d.on, i);
          const mid = (i: number) => low(i) + (reading(d.s, i) ?? 0);
          const up = (i: number) => low(i) + (d.s.max[i] ?? 0);
          if (d.across) return { ...d, line: levels(d.s), band: "" };
          return { ...d, line: columns(d.tone, low, mid), band: columns(d.tone, mid, up) };
        })
      : [],
  );

  /** times are the round moments under the plot that have room for their names. */
  const times = $derived.by(() => {
    if (!trends || points < 2 || width === 0) return [];
    const from = at(trends, 0).getTime();
    const long = points * trends.step * 1000;
    // A column that is one day has the day's name under its middle.
    const middle = trends.step === 86_400 ? pitch / 2 : 0;
    return marks(trends, points, Math.floor(width / 64))
      .filter((d) => d.getTime() <= Date.now())
      .map((d) => ({ x: ((d.getTime() - from) / long) * width + middle, label: mark(d, range) }))
      .filter((m) => m.x > 26 && m.x < width);
  });
  /** hand is where the name of the cursor's moment stands, kept inside the chart. */
  const hand = $derived(cursor !== null ? Math.max(56, Math.min(full - 56, x(cursor))) : null);

  /**
   * readout is the point the legend reads: the cursor's, or each series'
   * latest, or its mean where the chart asks for that. Beside a signal a leader
   * records too, the latest is the newest point of either, so a member that
   * leads now is not read at its last contact.
   */
  const readout = $derived(
    drawn.map((d) => {
      if (chart.mean && cursor === null) return { ...d, v: summarise(d.s).avg, leading: false };
      const i = cursor ?? Math.max(latest(d.s), leader ? latest(leader) : -1);
      const ok = i >= 0 && i < points;
      return { ...d, v: ok ? reading(d.s, i) : null, leading: ok && led(d.s, leader, i) };
    }),
  );

  /** peak is the highest value of the first line under the cursor, where it is more than the line shows. */
  const peak = $derived.by(() => {
    const [first, i] = [drawn[0], cursor];
    if (!first || i === null) return null;
    const [mid, up] = [reading(first.s, i), first.s.max[i] ?? null];
    return mid !== null && up !== null && up > mid * 1.05 ? up : null;
  });

  function point(e: PointerEvent) {
    if (points < 2 || pitch === 0) return;
    const box = (e.currentTarget as Element).getBoundingClientRect();
    cursor = Math.max(0, Math.min(points - 1, Math.floor((e.clientX - box.left) / pitch)));
  }

  function keys(e: KeyboardEvent) {
    if (points < 2) return;
    const here = cursor ?? points - 1;
    const page = Math.max(1, Math.round(points / 10));
    const to: Record<string, number> = {
      ArrowLeft: here - 1,
      ArrowRight: here + 1,
      PageUp: here - page,
      PageDown: here + page,
      Home: 0,
      End: points - 1,
    };
    const next = to[e.key];
    if (e.key === "Escape") {
      cursor = null;
    } else if (next !== undefined) {
      cursor = Math.max(0, Math.min(points - 1, next));
    } else {
      return;
    }
    e.preventDefault();
  }
</script>

<!-- A subgrid, so that a legend which wraps lowers the plots beside it too. -->
<section class="row-span-3 grid min-w-0 grid-cols-1 grid-rows-subgrid gap-y-2" aria-label={chart.title}>
  <div class="flex flex-col gap-1">
    <div class="flex items-baseline gap-x-1.5">
      <h3 class="text-sm font-medium text-ink">{chart.title}</h3>
      {#if unit && unit !== "B"}<span class="num text-xs text-ink-faint">{unit}</span>{/if}
      {#if peak !== null}
        <span class="ml-auto text-xs text-ink-faint">highest <span class="num">{value(peak, unit)}</span></span>
      {:else if over}
        <span class="ml-auto text-xs text-ink-faint">{over}</span>
      {:else if note}<span class="num ml-auto text-xs text-ink-faint">{note}</span>
      {/if}
    </div>
    <div class="flex flex-wrap items-baseline gap-x-4 gap-y-1">
      {#each readout as r (r.name)}
        <span class="flex items-baseline gap-1.5 text-sm">
          {#if r.leading}
            <span class="text-ink-faint" title="The leader has nobody to hear from">Is the leader</span>
          {:else}
            {#if drawn.length > 1}
              <span
                class="inline-block self-center {chart.columns && !r.across
                  ? `size-2 rounded-xs ${patch[r.tone]}`
                  : `h-0.5 w-3 rounded-full ${key[r.tone]}`}"
                aria-hidden="true"
              ></span>
            {/if}
            <span class="num text-ink">{value(r.v, unit)}</span>
            <span class="text-ink-mute">{r.label}</span>
          {/if}
        </span>
      {/each}
    </div>
  </div>

  <div class="relative" bind:clientWidth={full}>
    <svg
      class="block w-full overflow-visible outline-none print:h-auto focus-visible:ring-2 focus-visible:ring-signal
             focus-visible:ring-offset-4 focus-visible:ring-offset-surface"
      height={high + axis}
      viewBox="0 0 {full} {high + axis}"
      role="slider"
      tabindex="0"
      aria-label="{chart.title} over the last {range}"
      aria-valuemin={0}
      aria-valuemax={Math.max(0, points - 1)}
      aria-valuenow={cursor ?? Math.max(0, points - 1)}
      aria-valuetext={trends && points > 0
        ? `${moment(at(trends, cursor ?? points - 1), range)}: ` +
          readout.map((r) => (r.leading ? "Is the leader" : `${value(r.v, unit)} ${r.label}`)).join(", ")
        : "nothing recorded yet"}
      onpointermove={point}
      onpointerleave={() => (cursor = null)}
      onkeydown={keys}
      onblur={() => (cursor = null)}
    >
      {#each most > 0 ? [0, 0.5, 1] : [0] as f (f)}
        <line
          x1="0"
          x2={width}
          y1={y(f * top)}
          y2={y(f * top)}
          class={f === 0 ? "stroke-line" : "stroke-line-soft"}
          stroke-width="1"
        />
        <text x={width + 7} y={y(f * top) + 4} class="num fill-ink-faint text-2xs">{tick(f * top, unit)}</text>
      {/each}
      {#each times as m (m.x)}
        <line x1={m.x} x2={m.x} y1={high} y2={high + 4} class="stroke-line" stroke-width="1" />
        {#if hand === null || most === 0 || Math.abs(m.x - hand) > 88}
          <text x={m.x} y={high + 15} text-anchor="middle" class="num fill-ink-faint text-2xs">{m.label}</text>
        {/if}
      {/each}

      {#each shapes as s (s.name)}
        {#if s.band}<path d={s.band} class={pale[s.tone]} />{/if}
      {/each}
      {#each shapes as s (s.name)}
        {#if chart.columns && !s.across}
          <path d={s.line} class={fill[s.tone]} />
        {:else}
          <path
            d={s.line}
            class="fill-none {stroke[s.tone]}"
            stroke-width="2"
            stroke-linejoin="round"
            stroke-linecap="round"
          />
        {/if}
      {/each}

      {#if trends && most > 0 && cursor !== null && cursor < points && hand !== null}
        <line x1={x(cursor)} x2={x(cursor)} y1="0" y2={high + 4} class="stroke-ink-faint" stroke-width="1" />
        {#if !chart.columns}
          {#each readout as r (r.name)}
            {#if r.v}
              <circle cx={x(cursor)} cy={y(r.v)} r="4" class="{dot[r.tone]} stroke-surface" stroke-width="2" />
            {/if}
          {/each}
        {/if}
        <text x={hand} y={high + 15} text-anchor="middle" class="num fill-ink-mute text-2xs">
          {moment(at(trends, cursor), range)}
        </text>
      {/if}
    </svg>

    {#if missing}
      <p
        class="pointer-events-none absolute top-0 left-0 flex items-center justify-center px-4 text-center text-sm text-ink-faint"
        style="width: {width}px; height: {high}px"
      >
        {missing}
      </p>
    {/if}
  </div>

  <details class="text-sm print:hidden">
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
          {const s = $derived(summarise(d.s))}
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
