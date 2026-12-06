<script>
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

  const statusLabel = { running: 'en cours', done: '', failed: 'échec', cancelled: 'annulé', interrupted: 'interrompu' };
</script>

<svelte:window onkeydown={(e) => e.key === 'Escape' && onclose()} />

<aside class="history" aria-label="Historique">
  <div class="history-head">
    <h2>Historique</h2>
    <button type="button" class="link" onclick={onclose}>fermer</button>
  </div>
  {#if error}<p class="error">{error}</p>{/if}
  <ul class="plain">
    {#each runs as r (r.id)}
      <li>
        <button type="button" class="history-item" onclick={() => onopen(r.id)}>
          <span class="q">{r.input?.query || r.id}</span>
          <span class="muted small">
            {r.kind === 'research' ? 'approfondie · ' : r.input?.answer ? 'réponse · ' : ''}{new Date(r.created_at).toLocaleString()}
            {statusLabel[r.status] ? ` · ${statusLabel[r.status]}` : ''}
          </span>
        </button>
      </li>
    {:else}
      {#if !loading}<li class="muted">Aucune recherche.</li>{/if}
    {/each}
  </ul>
  {#if after}
    <button type="button" class="link" disabled={loading} onclick={more}>plus ancien</button>
  {/if}
</aside>
