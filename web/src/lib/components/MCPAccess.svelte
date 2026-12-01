<script lang="ts">
  import { onMount } from "svelte";
  import { api } from "../api";

  let enabled = $state(false);
  let ready = $state(false);
  let busy = $state(false);
  let token = $state("");
  let error = $state("");
  const secure = location.protocol === "https:";

  onMount(async () => {
    try {
      enabled = (await api.mcpStatus()).enabled;
      ready = true;
    } catch (e) { error = String(e); }
  });

  async function change(issue: boolean) {
    busy = true;
    error = token = "";
    try {
      if (issue) token = (await api.issueMCPToken()).token;
      else await api.revokeMCPToken();
      enabled = issue;
    } catch (e) { error = String(e); }
    finally { busy = false; }
  }
</script>

<section class="card">
  <div class="card-head"><h3 class="card-title">Доступ по MCP</h3></div>
  <div class="card-body stack-sm">
    {#if ready}
      <p>{enabled ? "MCP включён" : "MCP выключен"}</p>
      {#if secure}
        <code>{location.origin}/mcp</code>
        <span class="hint-text">В клиенте включите подтверждение каждого вызова apply_domain_route. Эта операция перезапускает sing-box.</span>
        {#if token}
          <label class="field">Скопируйте Bearer-токен. Он показан один раз.
            <input class="input" readonly value={token} />
          </label>
        {/if}
        <div class="row">
          <button class="btn" disabled={busy} onclick={() => change(true)}>{enabled ? "Заменить токен" : "Включить и выпустить токен"}</button>
          {#if enabled}<button class="btn danger" disabled={busy} onclick={() => change(false)}>Отозвать и выключить</button>{/if}
        </div>
      {:else}
        <span class="hint-text">Для управления токеном откройте панель по HTTPS. Порт по умолчанию 9443.</span>
      {/if}
    {/if}
    {#if error}<div class="callout err">{error}</div>{/if}
  </div>
</section>
