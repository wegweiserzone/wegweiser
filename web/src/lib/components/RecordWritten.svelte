<script lang="ts">
  /**
   * What a write did besides what was asked for.
   *
   * This is the whole reverse story in one place: the PTRs that were written
   * without being asked for, the ones that were not because another name
   * already claims the address (D3), and the reverse zones that would have to
   * exist first (D6). None of it is an error and none of it is a log line —
   * it is the answer to "what just happened", and hiding it is what makes
   * automation feel like something being done to you.
   */
  import type { Conflict, MissingZone, Record_ } from "#lib/api/index.ts";
  import Chip from "./Chip.svelte";

  let {
    generated = [],
    conflicts = [],
    missingZones = [],
  }: {
    generated?: Record_[];
    conflicts?: Conflict[];
    missingZones?: MissingZone[];
  } = $props();

  const anything = $derived(
    generated.length > 0 || conflicts.length > 0 || missingZones.length > 0,
  );
</script>

{#if anything}
  <div class="flex flex-col gap-2 rounded-md border border-line bg-raised px-3 py-2.5">
    {#each generated as record (record.id)}
      <p class="flex flex-wrap items-baseline gap-2 text-sm">
        <Chip tone="signal">Written</Chip>
        <span class="num">{record.name}</span>
        <span class="num text-ink-faint">{record.ttl} IN {record.type}</span>
        <span class="num">{record.data}</span>
      </p>
    {/each}

    <!-- No keys: one write can meet the same address or lack the same zone twice. -->
    {#each conflicts as clash}
      <p class="flex flex-wrap items-baseline gap-2 text-sm">
        {#if clash.heldBy}
          <Chip>Elsewhere</Chip>
          <span class="text-ink-mute">
            The reverse name of <span class="num text-ink">{clash.address}</span>
            {clash.heldBy === "NS" ? "is delegated at" : "is an alias of"}
            <span class="num text-ink">{clash.existingName}</span>, and the entry for
            <span class="num text-ink">{clash.requestedName}</span> belongs there. None was made
            here.
          </span>
        {:else if clash.policy === "last-wins"}
          <Chip tone="warn">Taken over</Chip>
          <span class="text-ink-mute">
            <span class="num text-ink">{clash.address}</span> pointed at
            <span class="num text-ink">{clash.existingName}</span> and now points at
            <span class="num text-ink">{clash.requestedName}</span>.
          </span>
        {:else}
          <Chip tone="warn">Kept</Chip>
          <span class="text-ink-mute">
            <span class="num text-ink">{clash.address}</span> still points at
            <span class="num text-ink">{clash.existingName}</span>, not
            <span class="num text-ink">{clash.requestedName}</span>. The first record keeps the
            name; nothing was overwritten.
          </span>
        {/if}
      </p>
    {/each}

    {#each missingZones as gap}
      <p class="flex flex-wrap items-baseline gap-2 text-sm">
        <Chip>No zone</Chip>
        <span class="text-ink-mute">
          <span class="num text-ink">{gap.address}</span> has no reverse here: it would need
          <span class="num text-ink">{gap.zoneName}</span>. Create it and the entry is filled
          in.
        </span>
      </p>
    {/each}
  </div>
{/if}
