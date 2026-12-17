<script>
  import { onMount } from 'svelte';
  import { useI18n } from '../lib/i18n-context.js';

  const { t } = useI18n();
  const url = '/api/admin/reranker';
  let state = $state(null);
  let enabled = $state(true);
  let loading = $state(true);
  let reference = $state('');
  let selected = $state('');
  let action = $state('');
  let error = $state('');
  let refreshFailed = $state(false);
  let notice = $state('');
  const ready = ['loaded', 'sleeping', 'unloaded', 'failed'];
  const selectable = $derived(state?.models.filter((model) => ready.includes(model.status)) ?? []);
  const transfers = $derived(state?.models.filter((model) => ['downloading', 'incomplete', 'loading'].includes(model.status)) ?? []);

  onMount(() => {
    const request = new AbortController();
    void refresh(request.signal);
    const timer = setInterval(() => {
      if (enabled && document.visibilityState === 'visible') void refresh(request.signal);
    }, 3500);
    return () => { request.abort(); clearInterval(timer); };
  });

  async function refresh(signal) {
    try {
      const response = await fetch(url, { signal, cache: 'no-store' });
      if (response.status === 404 || response.status === 403) {
        enabled = false;
        return;
      }
      if (!response.ok) throw new Error();
      state = await response.json();
      refreshFailed = false;
    } catch {
      if (!signal?.aborted) refreshFailed = true;
    } finally {
      loading = false;
    }
  }

  async function perform(kind, model) {
    if (action || !model) return;
    action = kind;
    error = '';
    notice = '';
    try {
      const response = await fetch(`${url}/${kind}`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ model }),
      });
      if (!response.ok) {
        if (response.status === 400) error = 'rerankerInvalidRef';
        else if (response.status === 409) error = 'rerankerNotReady';
        else if (response.status === 422) error = 'rerankerProbeFailed';
        else error = kind === 'download' ? 'rerankerDownloadFailed' : 'rerankerActivationFailed';
        return;
      }
      if (kind === 'download') reference = '';
      if (kind === 'activate') selected = '';
      notice = kind === 'download' ? 'rerankerDownloadStarted' : 'rerankerActivated';
      await refresh();
    } catch {
      error = kind === 'download' ? 'rerankerDownloadFailed' : 'rerankerActivationFailed';
    } finally {
      action = '';
    }
  }
</script>

{#if enabled}
  <section class="admin-form reranker-admin" aria-labelledby="reranker-title">
    <header>
      <h2 id="reranker-title">{t('rerankerTitle')}</h2>
      {#if state?.active}<p>{t('rerankerActive', { model: state.active })}</p>{/if}
      {#if loading}<p role="status">{t('modelsLoading')}</p>{/if}
      {#if refreshFailed}<p role="status">{t('rerankerCatalogFailed')}</p>{/if}
    </header>
    <form class="admin-field" onsubmit={(e) => { e.preventDefault(); void perform('download', reference.trim()); }}>
      <label for="reranker-ref">{t('rerankerReference')}</label>
      <input id="reranker-ref" type="text" bind:value={reference} placeholder="owner/repo:Q4_K_M" maxlength="225" spellcheck="false" disabled={!!action} />
      <p>{t('rerankerReferenceHelp')}</p>
      <button class="reranker-button" type="submit" disabled={!!action || !reference.trim()}>{t(action === 'download' ? 'rerankerSubmitting' : 'rerankerDownload')}</button>
    </form>
    {#if transfers.length}
      <ul class="plain admin-field" aria-label={t('rerankerTransfers')}>
        {#each transfers as model (model.id)}
          <li>
            <p>{model.id} · {t(`rerankerState.${model.status}`)}</p>
            {#if model.status === 'downloading'}
              {#if model.total > 0}
                <progress aria-label={model.id} max={model.total} value={model.done}></progress>
              {:else}
                <progress aria-label={model.id}></progress>
              {/if}
            {:else if model.status === 'incomplete'}
              <button type="button" class="link" disabled={!!action} onclick={() => perform('download', model.id)}>{t('rerankerResume')}</button>
            {/if}
          </li>
        {/each}
      </ul>
    {/if}
    <form class="admin-field" onsubmit={(e) => { e.preventDefault(); void perform('activate', selected); }}>
      <label for="reranker-model">{t('rerankerSelect')}</label>
      <select id="reranker-model" bind:value={selected} disabled={!!action || !selectable.length}>
        <option value="">{t('rerankerChoose')}</option>
        {#each selectable as model (model.id)}
          <option value={model.id}>{model.id}{model.id === state?.active ? ` (${t('rerankerCurrent')})` : ''}</option>
        {/each}
      </select>
      <button class="search-submit reranker-button" type="submit" disabled={!!action || !selected || selected === state?.active}>{t(action === 'activate' ? 'rerankerActivating' : 'rerankerActivate')}</button>
    </form>
    {#if notice}<p role="status">{t(notice)}</p>{/if}
    {#if error}<p class="error" role="alert">{t(error)}</p>{/if}
  </section>
{/if}
