<script>
  import { useI18n } from '../lib/i18n-context.js';

  const i18n = useI18n();
  const { t } = i18n;
  import { listRuns } from '../lib/run.svelte.js';

  let { onopen, onclose } = $props();

  let runs = $state([]);
  let after = $state('');
  let loading = $state(false);
  let error = $state('');

  // Read once when opened, then page by page on demand: no refresh timer.
  async function more() {
    loading = true;
    try {
      const page = await listRuns(after);
      runs = [...runs, ...page.runs];
      after = page.after || '';
      error = '';
    } catch (e) {
      error = e.message;
    } finally {
      loading = false;
    }
  }
  more();

</script>

<svelte:window onkeydown={(e) => e.key === 'Escape' && onclose()} />

<aside class="history" aria-label={t('history')}>
  <div class="history-head">
    <h2>{t('history')}</h2>
    <button type="button" class="link" onclick={onclose}>{t('close')}</button>
  </div>
  {#if error}<p class="error">{error}</p>{/if}
  <ul class="plain">
    {#each runs as r (r.id)}
      <li>
        <button type="button" class="history-item" onclick={() => onopen(r.id)}>
          <span class="q">{r.input?.query || r.id}</span>
          <span class="muted small">
            {r.kind === 'research' ? `${t('deepResearch')} · ` : r.input?.answer ? `${t('historyAnswer')} · ` : ''}{new Date(r.created_at).toLocaleString(i18n.locale)}
            {#if t(`history.${r.status}`)} · {t(`history.${r.status}`)}{/if}
          </span>
        </button>
      </li>
    {:else}
      {#if !loading}<li class="muted">{t('noSearches')}</li>{/if}
    {/each}
  </ul>
  {#if after}
    <button type="button" class="link" disabled={loading} onclick={more}>{t('olderSearches')}</button>
  {/if}
</aside>
