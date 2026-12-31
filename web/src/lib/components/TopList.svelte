<script lang="ts" module>
  /** Entry is one row: what it is about, how many queries, and where it leads. */
  export interface Entry {
    label: string;
    count: number;
    href?: string;
    /** Whether the label is a sentence about the row rather than a name out of a query. */
    prose?: boolean;
    /** How much more there was than before, where the list compares. */
    change?: string;
  }
</script>

<script lang="ts">
  /**
   * A list of what was asked most. Each row is filled as far as its share of
   * every query goes, so one that stands out does so before it is read.
   */
  import { share } from "#lib/traffic.ts";

  let {
    title,
    about = "",
    entries,
    total,
  }: { title: string; about?: string; entries: Entry[]; total: number } = $props();

  const id = $props.id();
</script>

<section class="flex min-w-0 flex-col gap-2.5" aria-labelledby={id}>
  <h2 {id} class="sign text-xs text-ink-mute">{title}</h2>
  <ol class="flex flex-col gap-px">
    {#each entries as entry (entry.label)}
      <li class="relative flex items-baseline gap-3 rounded-sm px-2 py-1">
        <span
          class="absolute inset-y-0 left-0 rounded-sm bg-line transition-[width] duration-160 ease-signal"
          style="width: {total ? (entry.count / total) * 100 : 0}%"
          aria-hidden="true"
        ></span>
        {#if entry.href}
          <a
            href={entry.href}
            title={entry.label}
            class="num relative min-w-0 flex-1 truncate text-sm text-ink underline-offset-2 hover:underline"
          >
            {entry.label}
          </a>
        {:else}
          <span
            title={entry.label}
            class="relative min-w-0 flex-1 truncate text-sm {entry.prose ? 'text-ink-mute' : 'num text-ink'}"
          >
            {entry.label}
          </span>
        {/if}
        <span class="num relative text-sm text-ink-mute">{entry.count.toLocaleString("en")}</span>
        <span class="num relative w-12 text-right text-sm text-ink">{share(entry.count, total)}</span>
        {#if entry.change}
          <span class="num relative w-14 text-right text-sm text-ink-mute">{entry.change}</span>
        {/if}
      </li>
    {/each}
  </ol>
  <p class="text-sm text-ink-mute">
    {#if entries.length === 0}None had as much as a thousandth of the queries.{/if}
    {about}
  </p>
</section>
