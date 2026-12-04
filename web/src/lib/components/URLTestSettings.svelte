<script lang="ts">
  import { onMount } from "svelte";
  import { api } from "../api";
  import type { URLTestOptions } from "../types";

  let form = $state<URLTestOptions | null>(null);
  const presets = [
    { name: "Gstatic", url: "https://www.gstatic.com/generate_204" },
    { name: "YouTube", url: "https://www.youtube.com/" },
    { name: "Cloudflare", url: "https://www.cloudflare.com/" },
  ];
  let preset = $state("");
  let customURL = $state("");
  let busy = $state(false);
  let error = $state("");
  let saved = $state(false);

  async function load() {
    error = "";
    try {
      form = await api.urlTestGet();
      preset = presets.find((p) => p.url === form?.url)?.url ?? "";
      customURL = preset ? "" : form.url;
    } catch (e) {
      error = e instanceof Error ? e.message : String(e);
    }
  }
  onMount(load);

  async function save(event: SubmitEvent) {
    event.preventDefault();
    if (!form || busy) return;
    busy = true;
    saved = false;
    error = "";
    try {
      form = await api.urlTestSave({ ...form, url: preset || customURL.trim() });
      saved = true;
    } catch (e) {
      error = e instanceof Error ? e.message : String(e);
    } finally { busy = false; }
  }
</script>

<details>
  <summary>Настройки автовыбора</summary>
  {#if form}
    <form class="stack-sm" onsubmit={save} oninput={() => { saved = false; error = ""; }}>
      <div class="field">
        <label for="auto-url">URL проверки</label>
        <select id="auto-url" class="select" bind:value={preset} disabled={busy}>
          {#each presets as p (p.url)}
            <option value={p.url}>{p.name} — {p.url}</option>
          {/each}
          <option value="">Свой URL</option>
        </select>
        {#if !preset}
          <label for="auto-url-custom">Свой HTTPS URL</label>
          <input id="auto-url-custom" class="input mono" type="url" required pattern="https://.+" placeholder="https://example.com/check" bind:value={customURL} disabled={busy} />
        {/if}
        <span class="hint-text">sing-box измеряет время до ответа на HEAD-запрос. Ответ 403 тоже учитывается.</span>
      </div>
      <div class="grid-2">
        <div class="field">
          <label for="auto-interval">Интервал проверок</label>
          <input id="auto-interval" class="input" required list="auto-interval-presets" bind:value={form.interval} disabled={busy} />
          <datalist id="auto-interval-presets">
            <option value="1m"></option><option value="3m"></option><option value="5m"></option>
          </datalist>
          <span class="hint-text">От 30s до 30m включительно. Например, 1m или 3m.</span>
        </div>
        <div class="field">
          <label for="auto-tolerance">Порог переключения, мс</label>
          <input id="auto-tolerance" class="input" type="number" min="1" max="65535" step="1" required bind:value={form.tolerance} disabled={busy} />
          <span class="hint-text">При пороге 50 мс выигрыш в 20 мс сохранит текущий сервер.</span>
        </div>
      </div>
      <div><button class="btn sm" disabled={busy}>Сохранить</button></div>
      {#if saved}<p role="status">Сохранено. Для активации нажмите "Применить и перезапустить".</p>{/if}
    </form>
  {:else if !error}
    <p>Загрузка настроек…</p>
  {/if}
  {#if error}
    <div class="callout err" role="alert">{error}
      {#if !form}<button class="btn sm" onclick={load}>Повторить</button>{/if}
    </div>
  {/if}
</details>

<style>
  summary { cursor: pointer; font-weight: 500; }
  form { margin-top: 12px; }
</style>
