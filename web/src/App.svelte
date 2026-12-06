<script>
  import RunView from './components/RunView.svelte';
  import History from './components/History.svelte';
  import { startSearch } from './lib/run.svelte.js';

  // The route lives in the hash (#/run/<id>), so a reload or a shared link
  // reopens the run, replayed from the server's journal.
  function parseRoute() {
    const m = location.hash.match(/^#\/run\/([^/?#]+)/);
    return m ? decodeURIComponent(m[1]) : '';
  }

  let runId = $state(parseRoute());
  let query = $state('');
  let answer = $state(localStorage.getItem('bapsearch.answer') !== 'false');
  let language = $state(localStorage.getItem('bapsearch.language') || '');
  let starting = $state(false);
  let error = $state('');
  let showHistory = $state(false);

  $effect(() => localStorage.setItem('bapsearch.answer', String(answer)));
  $effect(() => localStorage.setItem('bapsearch.language', language));

  function onHashChange() {
    const id = parseRoute();
    // Hashes that are not routes (an in-page anchor) leave the run alone.
    if (id || location.hash === '' || location.hash === '#/') runId = id;
  }

  async function submit(event) {
    event.preventDefault();
    const q = query.trim();
    if (!q || starting) return;
    starting = true;
    error = '';
    try {
      const input = { query: q, answer };
      if (language) input.language = language;
      const id = await startSearch(input);
      location.hash = `#/run/${encodeURIComponent(id)}`;
    } catch (e) {
      error = e.message;
    } finally {
      starting = false;
    }
  }

  function openRun(id) {
    showHistory = false;
    query = '';
    location.hash = `#/run/${encodeURIComponent(id)}`;
  }

  // A run opened from the history or a link fills the search box with its
  // question, ready to be edited and asked again.
  function onInput(input) {
    if (input?.query && !query) query = input.query;
  }
</script>

<svelte:window onhashchange={onHashChange} />

<header class:home={!runId}>
  <a class="brand" href="#/" onclick={() => (query = '')}>bapsearch</a>
  <form onsubmit={submit} role="search">
    <input
      type="search"
      name="q"
      bind:value={query}
      placeholder="Rechercher, ou poser une question"
      autocomplete="off"
      aria-label="Recherche"
    />
    <button type="submit" disabled={starting || !query.trim()}>{answer ? 'Demander' : 'Chercher'}</button>
    <div class="options">
      <label title="Écrire une réponse citée à partir des pages lues">
        <input type="checkbox" bind:checked={answer} /> réponse citée
      </label>
      <label>
        langue
        <select bind:value={language} aria-label="Langue des résultats">
          <option value="">par défaut</option>
          <option value="fr">français</option>
          <option value="en">anglais</option>
          <option value="auto">automatique</option>
        </select>
      </label>
      <button type="button" class="link" onclick={() => (showHistory = !showHistory)} aria-expanded={showHistory}>
        historique
      </button>
    </div>
  </form>
  {#if error}<p class="error" role="alert">{error}</p>{/if}
</header>

{#if showHistory}
  <History onopen={openRun} onclose={() => (showHistory = false)} />
{/if}

<main>
  {#if runId}
    {#key runId}
      <RunView id={runId} {onInput} onopen={openRun} />
    {/key}
  {/if}
</main>
