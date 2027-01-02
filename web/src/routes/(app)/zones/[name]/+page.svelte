<script lang="ts">
  /**
   * The records of one zone.
   *
   * A record this server generated cannot be edited in place; it follows the
   * record it came from, so the edit offers to detach it instead, which is
   * exactly what D4 says the way out is.
   */
  import { untrack } from "svelte";

  import { invalidateAll } from "$app/navigation";
  import { asked } from "#lib/asked.ts";
  import { api, ApiError, NetworkError } from "#lib/api/index.ts";
  import type { Conflict, LameNameServer, MissingZone, Record_ } from "#lib/api/index.ts";
  import { relative } from "#lib/format.ts";
  import { everyType } from "#lib/records.ts";
  import { notSeconds } from "#lib/seconds.ts";
  import { standing } from "#lib/standing.svelte.ts";
  import Button from "#lib/components/Button.svelte";
  import ReadOnly from "#lib/components/ReadOnly.svelte";
  import Chip from "#lib/components/Chip.svelte";
  import Dialog from "#lib/components/Dialog.svelte";
  import Empty from "#lib/components/Empty.svelte";
  import Field from "#lib/components/Field.svelte";
  import Notice from "#lib/components/Notice.svelte";
  import Pager from "#lib/components/Pager.svelte";
  import RecordWritten from "#lib/components/RecordWritten.svelte";
  import RData from "#lib/components/RData.svelte";
  import Table from "#lib/components/Table.svelte";
  import type { Column } from "#lib/components/Table.svelte";
  import TypeField from "#lib/components/TypeField.svelte";

  let { data } = $props();
  const zone = $derived(data.zone);
  /** A change reads the zone again. It is still the same one, and this says so. */
  const zoneId = $derived(data.zone.id);
  const writable = $derived(standing.writes.allowed);

  /**
   * The listing is the server's, not this page's.
   */
  let records = $state<Record_[]>([]);
  /**
   * The version of the zone the listing was read at. Every write sends it back,
   * so a change somebody else made in between is not silently written over
   * (D57).
   */
  let tag = $state<string | undefined>(undefined);
  let loading = $state(true);
  let trouble = $state<string | null>(null);

  let search = $state("");
  let typeFilter = $state("");

  /** Name servers this zone points at and has no address for (RFC 1912 §2.8). */
  let lame = $state<LameNameServer[]>([]);
  let pageIndex = $state(0);
  let pageSize = $state(250);
  /** The cursor that opens each page. The first page has none. */
  let cursors = $state<(string | undefined)[]>([undefined]);
  let nextCursor = $state<string | undefined>(undefined);

  // What the last write caused, kept until the next one.
  let written = $state<{
    generated: Record_[];
    conflicts: Conflict[];
    missingZones: MissingZone[];
  } | null>(null);

  const columns: Column[] = [
    { label: "Name" },
    { label: "Type", width: "7rem" },
    { label: "TTL", align: "right", width: "6rem", narrow: false },
    { label: "Data" },
    { label: "", width: "7.5rem" },
  ];

  /** managed reports a record this server writes and maintains. */
  function managed(r: Record_): boolean {
    return r.managedBy !== undefined || r.managedKind !== undefined;
  }

  /** turn is the newest reading. An older one that answers later is dropped. */
  let turn = 0;

  async function load() {
    const mine = ++turn;
    loading = true;
    trouble = null;
    try {
      const { body: answer, tag: read } = await api.getTagged("/zones/{zoneId}/records", {
        path: { zoneId: zone.id },
        query: {
          limit: pageSize,
          cursor: cursors[pageIndex],
          ...(search.trim() ? { search: search.trim() } : {}),
          ...(typeFilter ? { type: typeFilter } : {}),
        },
      });
      if (mine !== turn) return;
      records = answer.items;
      tag = read;
      nextCursor = answer.nextCursor;
      // The last row of the last page is gone, and the page with it.
      if (records.length === 0 && pageIndex > 0) {
        pageIndex--;
        return load();
      }
      // Remember what opens the page after this one, so Next can go there and
      // Previous can come back without re-walking from the start.
      if (answer.nextCursor) cursors[pageIndex + 1] = answer.nextCursor;
    } catch (err) {
      if (mine !== turn) return;
      // The tag stays: a dialog may be open, and sending its change without one
      // would write over whatever was changed meanwhile.
      records = [];
      nextCursor = undefined;
      trouble =
        err instanceof NetworkError
          ? "The server did not answer."
          : err instanceof ApiError
            ? (err.detail ?? err.title)
            : "The records could not be read.";
    } finally {
      if (mine === turn) loading = false;
    }
  }

  /**
   * checkGlue reads the zone by identifier, which is where the one defect a
   * zone can have that looks like health travels. The listing this page was
   * navigated from does not carry it.
   */
  async function checkGlue() {
    try {
      const detail = await api.get("/zones/{zoneId}", { path: { zoneId: zone.id } });
      lame = detail.lameNameServers;
    } catch {
      // A diagnosis that cannot be made is not a failure worth a banner: the
      // records themselves are what this page is for.
      lame = [];
    }
  }

  /** restart goes back to the first page, which every change to the query does. */
  function restart() {
    cursors = [undefined];
    pageIndex = 0;
  }

  // Typing narrows server-side, so it is one request per pause rather than one
  // per keystroke.
  let debounce: ReturnType<typeof setTimeout> | undefined;
  function onSearch(value: string) {
    search = value;
    clearTimeout(debounce);
    debounce = setTimeout(() => {
      restart();
      load();
    }, 200);
  }

  $effect(() => {
    // The zone's identity is the only thing this reacts to. Everything inside
    // is untracked because load reads the paging state and restart writes it:
    // an effect that depends on what it changes re-runs itself for ever, and
    // the table sits on "Reading the records…" while it does.
    void zoneId;
    untrack(() => {
      restart();
      load();
      checkGlue();
    });
  });

  async function afterWrite(result: {
    generated?: Record_[];
    conflicts?: Conflict[];
    missingZones?: MissingZone[];
  }) {
    written = {
      generated: result.generated ?? [],
      conflicts: result.conflicts ?? [],
      missingZones: result.missingZones ?? [],
    };
    await load();
    await checkGlue();
    // The serial moved, and the strip above shows it.
    await invalidateAll();
  }

  /** why says what went wrong, and notes whether a reload is the answer. */
  function why(err: unknown, fallback: string): string {
    stale = err instanceof ApiError && err.stale;
    if (stale) {
      return "This zone was changed after this page read it, so nothing was written. Reload to see it as it is now, then send this again.";
    }
    if (err instanceof ApiError) return err.detail ?? err.title;
    if (err instanceof NetworkError) return "The server did not answer.";
    return fallback;
  }

  /* ── Adding ───────────────────────────────────────────────────────────── */

  let adding = $state(false);
  let newName = $state("");
  let newType = $state("A");
  let newTtl = $state("");
  /** Left empty, the zone's default is used. */
  const newTtlProblem = $derived(newTtl.trim() ? notSeconds(newTtl) : undefined);
  let newData = $state("");
  let newInvalid = $state(false);
  let refused = $state<string | null>(null);
  /** stale is a refusal because the zone moved on, which a reload answers. */
  let stale = $state(false);
  let working = $state(false);

  /** changed is the open record as somebody else left it, when a reload found it changed. */
  let changed = $state<string | null>(null);

  /** line writes a record the way a zonefile does. */
  const line = (r: Record_) => `${r.name} ${r.ttl} IN ${r.type} ${r.data}`;

  /**
   * reread reads the zone afresh after a stale refusal. What was typed stays.
   * A field nobody touched takes the value it has now, or saving would put back
   * what somebody else has just changed.
   */
  async function reread() {
    refused = null;
    stale = false;
    const open = editing ?? removing;
    await load();
    if (open) {
      try {
        const { body: now, tag: read } = await api.getTagged("/records/{recordId}", {
          path: { recordId: open.id },
        });
        if (line(now) !== line(open)) changed = line(now);
        if (editing) {
          if (editTtl === String(open.ttl)) editTtl = String(now.ttl);
          if (editData === open.data) editData = now.data;
          editing = now;
        } else if (removing) {
          removing = now;
        }
        tag = read;
      } catch (err) {
        refused = why(err, "The record could not be read again.");
      }
    }
    await invalidateAll();
  }

  /** openAdding starts a new record from empty. */
  function openAdding() {
    adding = true;
    refused = null;
    newName = "";
    newData = "";
  }

  // The command palette opens the new record with ?new.
  $effect(() => {
    if (asked("new") && writable) openAdding();
  });

  /** qualify completes a relative name against the apex, the way a zonefile does. */
  function qualify(name: string): string {
    const typed = name.trim();
    if (typed === "" || typed === "@") return zone.name;
    if (typed.endsWith(".")) return typed;
    return `${typed}.${zone.name}`;
  }

  const commonTypes = ["A", "AAAA", "CNAME", "MX", "TXT", "NS", "SRV", "CAA", "PTR"];

  async function add(event: SubmitEvent) {
    event.preventDefault();
    working = true;
    refused = null;
    try {
      const ttl = newTtl.trim();
      const result = await api.post("/zones/{zoneId}/records", {
        path: { zoneId: zone.id },
        header: { "If-Match": tag },
        body: {
          name: qualify(newName),
          type: newType.trim().toUpperCase(),
          data: newData.trim(),
          ...(ttl ? { ttl: Number(ttl) } : {}),
        },
      });
      adding = false;
      newName = "";
      newData = "";
      newTtl = "";
      restart();
      await afterWrite(result);
    } catch (err) {
      refused = why(err, "The record could not be added.");
    } finally {
      working = false;
    }
  }

  /* ── Editing ──────────────────────────────────────────────────────────── */

  let editing = $state<Record_ | null>(null);
  $effect(() => {
    if (!editing && !removing) changed = null;
  });
  let editTtl = $state("");
  const editTtlProblem = $derived(notSeconds(editTtl));
  let editData = $state("");
  let editInvalid = $state(false);
  /** The record a generated one follows, written out rather than identified. */
  let source = $state<string | null>(null);

  async function startEdit(record: Record_) {
    editing = record;
    editTtl = String(record.ttl);
    editData = record.data;
    refused = null;
    source = null;

    // A ULID tells a person nothing. One request turns it into the record
    // they would have to change to change this one.
    if (record.managedBy) {
      try {
        const from = await api.get("/records/{recordId}", {
          path: { recordId: record.managedBy },
        });
        source = line(from);
      } catch {
        // It may be gone, or in a zone this token cannot read. The dialog
        // still works; it just cannot name what it came from.
      }
    }
  }

  async function saveEdit(event: SubmitEvent) {
    event.preventDefault();
    if (!editing) return;
    working = true;
    refused = null;
    try {
      const ttl = editTtl.trim();
      const typed = editData.trim();
      const result = await api.patch("/records/{recordId}", {
        path: { recordId: editing.id },
        header: { "If-Match": tag },
        body: {
          ...(ttl === String(editing.ttl) ? {} : { ttl: Number(ttl) }),
          ...(typed === editing.data ? {} : { data: typed }),
        },
      });
      editing = null;
      await afterWrite(result);
    } catch (err) {
      refused = why(err, "The record could not be changed.");
    } finally {
      working = false;
    }
  }

  async function detach() {
    if (!editing) return;
    working = true;
    refused = null;
    try {
      const result = await api.post("/records/{recordId}/detach", {
        path: { recordId: editing.id },
        header: { "If-Match": tag },
      });
      editing = result.record;
      await afterWrite(result);
    } catch (err) {
      refused = why(err, "The record could not be taken over.");
    } finally {
      working = false;
    }
  }

  /* ── Removing ─────────────────────────────────────────────────────────── */

  let removing = $state<Record_ | null>(null);

  async function remove() {
    if (!removing) return;
    working = true;
    refused = null;
    try {
      await api.delete("/records/{recordId}", {
        path: { recordId: removing.id },
        header: { "If-Match": tag },
      });
      removing = null;
      written = null;
      await load();
      await checkGlue();
      await invalidateAll();
    } catch (err) {
      refused = why(err, "The record could not be deleted.");
    } finally {
      working = false;
    }
  }

  /** The type's colour says what kind of thing it is before the letters do. */
  const typeInk: Record<string, string> = {
    A: "text-info",
    AAAA: "text-info",
    PTR: "text-signal",
    CNAME: "text-warn",
    SOA: "text-ok",
    NS: "text-ok",
  };

  /** Rows repeat the owner name only when it changes, the way a zonefile does. */
  function repeats(index: number): boolean {
    return index > 0 && records[index - 1]?.name === records[index]?.name;
  }
</script>

<div class="flex shrink-0 flex-wrap items-center gap-2 border-b border-line px-4 py-2.5 sm:px-5">
  <label
    class="flex h-8 min-w-0 flex-1 items-center gap-2 sm:min-w-[20rem] sm:flex-none rounded-md border border-line bg-surface
           px-2.5 transition-colors focus-within:border-signal"
  >
    <svg
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      stroke-width="2"
      class="size-3.5 shrink-0 text-ink-faint"
      aria-hidden="true"
    >
      <circle cx="11" cy="11" r="7" />
      <path d="m16.5 16.5 4 4" stroke-linecap="round" />
    </svg>
    <input
      value={search}
      oninput={(e) => onSearch(e.currentTarget.value)}
      placeholder="search names and data…"
      aria-label="Search records"
      autocomplete="off"
      spellcheck="false"
      class="num min-w-0 flex-1 bg-transparent text-sm outline-none placeholder:text-ink-faint"
    />
    {#if search}
      <button
        type="button"
        onclick={() => onSearch("")}
        aria-label="Clear the search"
        class="grid size-4 cursor-pointer place-items-center rounded-sm text-ink-faint
               hover:text-ink"
      >
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" class="size-3">
          <path d="M6 6l12 12M18 6L6 18" stroke-linecap="round" />
        </svg>
      </button>
    {/if}
  </label>

  <label class="flex items-center gap-2">
    <span class="sr-only">Filter by type</span>
    <select
      value={typeFilter}
      onchange={(e) => {
        typeFilter = e.currentTarget.value;
        restart();
        load();
      }}
      class="num h-8 cursor-pointer rounded-md border border-line bg-surface px-2 text-sm
             text-ink outline-none focus:border-signal"
    >
      <option value="">any type</option>
      {#each everyType as type (type)}
        <option value={type}>{type}</option>
      {/each}
    </select>
  </label>

  {#if writable}
    <Button
      weight="primary"
      class="ml-auto"
      onclick={openAdding}
    >
      + New record
    </Button>
  {:else}
    <ReadOnly class="ml-auto" />
  {/if}
</div>

<div class="flex flex-1 flex-col overflow-auto">
  {#if trouble}
    <div class="px-5 pt-4">
      <Notice tone="crit" title="The records could not be listed">
        {trouble}
        {#snippet actions()}
          <Button onclick={load}>Try again</Button>
        {/snippet}
      </Notice>
    </div>
  {/if}

  {#each lame as server (server.target)}
    <div class="px-5 pt-4">
      <Notice tone="warn" title="A name server here has no address">
        <code class="num text-ink">{server.target}</code> answers for
        <code class="num text-ink">{server.owner}</code>, and this zone holds no A or AAAA
        for it, so a resolver referred here is told, authoritatively, that the name does not
        exist. Give it an address, or point the delegation at a name server outside this
        zone.
        {#snippet actions()}
          {#if writable}
            <Button
              onclick={() => {
                adding = true;
                refused = null;
                newName = relative(server.target, zone.name);
                newType = "A";
                newData = "";
              }}
            >
              Add its address
            </Button>
          {/if}
        {/snippet}
      </Notice>
    </div>
  {/each}

  {#if written}
    <div class="px-5 pt-4">
      <RecordWritten
        generated={written.generated}
        conflicts={written.conflicts}
        missingZones={written.missingZones}
      />
    </div>
  {/if}

  <Table {columns} items={records} key={(r) => r.id}>
    {#snippet row(record: Record_)}
      {const index = $derived(records.indexOf(record))}
      <td class="num py-1.5 pr-3 pl-5 text-base">
        {#if repeats(index)}
          <span class="text-ink-faint" title={record.name}>⌐</span>
        {:else}
          <span class={record.name === zone.name ? "text-ink-faint" : ""}>
            {relative(record.name, zone.name)}
          </span>
        {/if}
      </td>

      <td class="num px-3 py-1.5 text-sm font-medium {typeInk[record.type] ?? ''}">
        {record.type}
      </td>

      <td
        class="num px-3 py-1.5 text-right {record.ttl === zone.defaultTtl
          ? 'text-ink-faint'
          : 'text-ink'}"
      >
        {record.ttl}
      </td>

      <!-- Where a record came from is said beside it, and only when it is not
           the usual answer of somebody having written it: a column of dashes
           took a fifth of the row to say nothing on nearly every line. -->
      <td class="px-3 py-1.5">
        <span class="flex min-w-0 items-center gap-2">
          <span class="num max-w-[22ch] truncate sm:max-w-[44ch]" title={record.data}>
            {record.data}
          </span>
          {#if managed(record)}
            <Chip title="Written and maintained by this server">generated</Chip>
          {:else if record.name === zone.name && (record.type === "SOA" || record.type === "NS")}
            <Chip title="Part of the zone itself">zone</Chip>
          {/if}
        </span>
      </td>

      <td class="py-1.5 pr-5 pl-3 text-right">
        <div class="flex justify-end gap-0.5">
          <!-- Asking is a read, so a session that may only read has it too. -->
          <a
            href="/ask?name={encodeURIComponent(record.name)}&type={encodeURIComponent(record.type)}"
            aria-label="Ask what the server answers for {record.name} {record.type}"
            title="Ask what the server answers"
            class="grid size-6 place-items-center rounded-sm text-ink-faint transition-colors
                   hover:bg-raised hover:text-ink"
          >
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" class="size-3.5">
              <path d="M11 4a7 7 0 1 0 0 14 7 7 0 0 0 0-14M20 20l-4-4" />
            </svg>
          </a>
          <a
            href="/history?name={encodeURIComponent(record.name)}"
            aria-label="History of {record.name}"
            title="What happened to this name"
            class="grid size-6 place-items-center rounded-sm text-ink-faint transition-colors
                   hover:bg-raised hover:text-ink"
          >
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" class="size-3.5">
              <path d="M3 12a9 9 0 1 0 3-6.7M3 4v5h5M12 8v4l3 2" />
            </svg>
          </a>
          {#if writable && record.type !== "SOA"}
            <button
              type="button"
              onclick={() => startEdit(record)}
              aria-label="Edit {record.name} {record.type}"
              class="grid size-6 cursor-pointer place-items-center rounded-sm text-ink-faint
                     transition-colors hover:bg-raised hover:text-ink"
            >
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" class="size-3.5">
                <path d="M4 20h4L19 9l-4-4L4 16v4Z" />
              </svg>
            </button>
            <button
              type="button"
              onclick={() => ((removing = record), (refused = null))}
              aria-label="Delete {record.name} {record.type}"
              class="grid size-6 cursor-pointer place-items-center rounded-sm text-ink-faint
                     transition-colors hover:bg-crit-lo hover:text-crit"
            >
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" class="size-3.5">
                <path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13" />
              </svg>
            </button>
          {/if}
        </div>
      </td>
    {/snippet}

    {#snippet empty()}
      {#if loading}
        <p class="text-center text-base text-ink-faint">Reading the records…</p>
      {:else if search.trim() || typeFilter}
        <Empty title="Nothing matches">
          Nothing in this zone
          {#if search.trim()}contains <span class="num text-ink">{search}</span>{/if}{#if search.trim() && typeFilter}
            and
          {/if}{#if typeFilter}is a <span class="num text-ink">{typeFilter}</span> record{/if}.
          {#snippet actions()}
            <Button
              onclick={() => {
                typeFilter = "";
                onSearch("");
              }}
            >
              Clear the filters
            </Button>
          {/snippet}
        </Empty>
      {:else}
        <Empty title="An empty zone">
          This zone has its start of authority and its name server and nothing else. Add an
          address record and, if this server holds the reverse zone, the matching PTR is
          written with it.
          {#snippet actions()}
            {#if writable}
              <Button weight="primary" onclick={openAdding}>+ New record</Button>
            {/if}
          {/snippet}
        </Empty>
      {/if}
    {/snippet}
  </Table>
</div>

<Pager
  page={pageIndex}
  size={pageSize}
  shown={records.length}
  hasNext={nextCursor !== undefined}
  busy={loading}
  onchange={({ page, size }) => {
    if (size !== pageSize) {
      pageSize = size;
      restart();
    } else {
      pageIndex = page;
    }
    load();
  }}
/>

{#snippet refusal()}
  {#if refused}
    <div
      class="flex items-start justify-between gap-3 rounded-md border border-line border-l-2
             border-l-crit bg-raised px-3 py-2 text-base text-ink-mute"
      role="alert"
    >
      <p>{refused}</p>
      {#if stale}
        <Button type="button" onclick={reread}>Reload</Button>
      {/if}
    </div>
  {:else if changed}
    <Notice tone="warn" title="Somebody else changed this record">
      It is now <code class="num text-ink">{changed}</code>.
    </Notice>
  {/if}
{/snippet}

<!-- Add ---------------------------------------------------------------- -->
<Dialog bind:open={adding} title="New record">
  <form id="add-record" class="flex flex-col gap-4" onsubmit={add}>
    <div class="grid grid-cols-[minmax(0,1fr)_10rem] gap-3">
      <Field
        label="Name"
        bind:value={newName}
        placeholder="www"
        autocomplete="off"
        spellcheck={false}
        hint="Relative to the zone, empty or @ is the apex itself."
      />
      <TypeField bind:value={newType} />
    </div>
    <RData type={newType} bind:value={newData} bind:invalid={newInvalid} />
    <Field
      label="TTL"
      bind:value={newTtl}
      placeholder={String(zone.defaultTtl)}
      inputmode="numeric"
      problem={newTtlProblem}
      hint="Left empty, the zone's default is used."
    />

    {@render refusal()}
  </form>

  {#snippet actions()}
    <Button weight="quiet" onclick={() => (adding = false)}>Cancel</Button>
    <Button
      weight="primary"
      type="submit"
      form="add-record"
      disabled={working || newInvalid || Boolean(newTtlProblem) || !newData.trim() || !newType.trim()}
    >
      {working ? "Adding…" : "Add record"}
    </Button>
  {/snippet}
</Dialog>

<!-- Edit --------------------------------------------------------------- -->
<Dialog
  open={editing !== null}
  onclose={() => (editing = null)}
  title="Edit {editing ? relative(editing.name, zone.name) : ''} {editing?.type ?? ''}"
>
  {#if editing && managed(editing)}
    <Notice tone="signal" title="This server maintains this record">
      {#if source}
        It follows
        <code class="num text-ink">{source}</code>, so editing it here is refused: the next
        time that record is written, this one would be written over.
      {:else}
        It was written by this server and follows the record it came from, so editing it here
        is refused.
      {/if}
      Take it over and it stops following: from then on it is yours to change and yours to
      keep correct.
    </Notice>
  {/if}

  <form id="edit-record" class="flex flex-col gap-4" onsubmit={saveEdit}>
    <RData
      type={editing?.type ?? ""}
      bind:value={editData}
      bind:invalid={editInvalid}
      disabled={editing !== null && managed(editing)}
    />
    <Field
      label="TTL"
      bind:value={editTtl}
      inputmode="numeric"
      problem={editTtlProblem}
      disabled={editing !== null && managed(editing)}
    />

    {@render refusal()}
  </form>

  {#snippet actions()}
    <Button weight="quiet" onclick={() => (editing = null)}>Cancel</Button>
    {#if editing && managed(editing)}
      <Button weight="primary" onclick={detach} disabled={working}>
        {working ? "Taking over…" : "Take it over"}
      </Button>
    {:else}
      <Button
        weight="primary"
        type="submit"
        form="edit-record"
        disabled={working || editInvalid || Boolean(editTtlProblem)}
      >
        {working ? "Saving…" : "Save"}
      </Button>
    {/if}
  {/snippet}
</Dialog>

<!-- Delete ------------------------------------------------------------- -->
<Dialog
  open={removing !== null}
  onclose={() => (removing = null)}
  title="Delete this record"
>
  <p class="num rounded-md border border-line bg-raised px-3 py-2 text-sm">
    {removing?.name}
    {removing?.ttl} IN {removing?.type}
    {removing?.data}
  </p>
  <p class="text-base text-ink-mute">
    {#if removing && managed(removing)}
      This record was generated. Deleting it here removes it now, and it comes back the next
      time the record it follows is written.
    {:else}
      Anything this server generated from it goes too. The history keeps both, so
      <code class="num text-ink">weg zone rollback</code> can put them back.
    {/if}
  </p>

  {@render refusal()}

  {#snippet actions()}
    <Button weight="quiet" onclick={() => (removing = null)}>Cancel</Button>
    <Button
      weight="primary"
      onclick={remove}
      disabled={working}
      class="border-crit bg-crit text-ground hover:border-crit hover:bg-crit"
    >
      {working ? "Deleting…" : "Delete record"}
    </Button>
  {/snippet}
</Dialog>
