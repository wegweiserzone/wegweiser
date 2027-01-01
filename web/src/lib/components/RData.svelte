<script lang="ts">
  /**
   * A record's data, as the parts it is made of.
   */
  import { assemble, disassemble, shapeOf } from "#lib/rdata.ts";
  import Field from "./Field.svelte";

  let {
    type,
    value = $bindable(""),
    disabled = false,
    invalid = $bindable(false),
  }: {
    type: string;
    value?: string;
    disabled?: boolean;
    /** Set while a part says what is wrong with it, so the form can wait. */
    invalid?: boolean;
  } = $props();

  const shape = $derived(shapeOf(type));

  /** Whether the person asked for the line itself rather than the parts. */
  let raw = $state(false);

  /** Whether the parts can show the value and give it back unchanged. */
  const fits = $derived(!shape || disassemble(shape, value) !== undefined);

  /**
   * Set once a value came that does not fit. It stays until somebody asks for
   * the parts, or the line would turn into them under the cursor.
   */
  let whole = $state(false);

  /** The parts, kept separately so an empty one does not lose its place. */
  let parts = $state<string[]>([]);

  /**
   * The parts somebody has moved on from. A part is judged only then: an
   * address is wrong at every keystroke until the last, and saying so while
   * it is typed would be noise.
   */
  let left = $state<boolean[]>([]);

  // Re-read the parts whenever the type changes or the value arrives from
  // outside: opening the editor on an existing record is the case that
  // matters, and it is the only one that writes `value` from elsewhere.
  let lastType = $state("");
  let lastValue = $state("");
  $effect(() => {
    if (type === lastType && value === lastValue) return;
    if (type !== lastType) whole = false;
    lastType = type;
    lastValue = value;
    parts = (shape && disassemble(shape, value)) ?? [];
    left = [];
    if (!fits) whole = true;
  });

  function edit(index: number, next: string) {
    if (!shape) return;
    parts[index] = next;
    value = assemble(shape, parts);
    lastValue = value;
  }

  const preview = $derived(value.trim());

  const problems = $derived(
    shape && !raw && !whole
      ? shape.parts.map((part, i) => {
          const typed = (parts[i] ?? "").trim();
          return left[i] && typed && part.check ? part.check(typed) : undefined;
        })
      : [],
  );

  $effect(() => {
    invalid = problems.some(Boolean);
  });
</script>

{#if shape && !raw && !whole}
  <div class="flex flex-col gap-3">
    <div class="grid gap-3 {shape.parts.length > 2 ? 'sm:grid-cols-2' : ''}">
      {#each shape.parts as part, i (part.label)}
        {#if part.options}
          <div class="flex flex-col gap-1.5">
            <label for="rdata-{i}" class="text-sm font-medium text-ink-mute">{part.label}</label>
            <input
              id="rdata-{i}"
              list="rdata-{i}-options"
              value={parts[i] ?? ""}
              {disabled}
              oninput={(e) => edit(i, e.currentTarget.value)}
              placeholder={part.placeholder}
              autocomplete="off"
              spellcheck="false"
              class="num h-9 w-full rounded-md border border-line bg-surface px-3 text-base
                     text-ink outline-none transition-colors focus:border-signal
                     disabled:cursor-not-allowed disabled:bg-raised"
            />
            <datalist id="rdata-{i}-options">
              {#each part.options as option (option)}
                <option value={option}></option>
              {/each}
            </datalist>
            {#if part.hint}<p class="text-sm text-ink-mute">{part.hint}</p>{/if}
          </div>
        {:else}
          <Field
            id="rdata-{i}"
            label={part.label}
            hint={part.hint}
            placeholder={part.placeholder}
            inputmode={part.number ? "numeric" : undefined}
            autocomplete="off"
            spellcheck={false}
            {disabled}
            value={parts[i] ?? ""}
            problem={problems[i]}
            oninput={(e) => edit(i, e.currentTarget.value)}
            onblur={() => (left[i] = true)}
          />
        {/if}
      {/each}
    </div>

    <div class="flex items-baseline gap-2">
      <span class="shrink-0 text-xs font-medium text-ink-mute">becomes</span>
      <code class="num min-w-0 flex-1 truncate text-sm text-ink-mute" title={preview}>
        {preview || shape.example}
      </code>
      <button
        type="button"
        onclick={() => (raw = true)}
        {disabled}
        class="shrink-0 cursor-pointer text-sm text-ink-mute underline-offset-2
               hover:text-ink hover:underline disabled:cursor-not-allowed"
      >
        Edit as one line
      </button>
    </div>
  </div>
{:else}
  <div class="flex flex-col gap-1.5">
    <Field
      label="Data"
      bind:value
      {disabled}
      placeholder={shape?.example ?? "in presentation format"}
      autocomplete="off"
      spellcheck={false}
      hint={fits
        ? "In presentation format, the way a zonefile writes it."
        : "The fields cannot show all of this value, so it is one line here, the way a zonefile writes it."}
    />
    {#if shape && fits}
      <button
        type="button"
        onclick={() => {
          raw = whole = false;
          lastValue = "";
        }}
        {disabled}
        class="cursor-pointer self-start text-sm text-ink-mute underline-offset-2
               hover:text-ink hover:underline disabled:cursor-not-allowed"
      >
        Back to the fields
      </button>
    {/if}
  </div>
{/if}
