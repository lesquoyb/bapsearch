<script>
  import { onMount } from 'svelte';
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
  let optionsOpen = $state(false);

  $effect(() => localStorage.setItem('bapsearch.answer', String(answer)));
  $effect(() => localStorage.setItem('bapsearch.language', language));

  onMount(() => {
    const url = new URL(location.href);
    const initialQuery = url.searchParams.get('q')?.trim();
    if (!runId && initialQuery) {
      query = initialQuery;
      void search();
    }
  });

  function onHashChange() {
    const id = parseRoute();
    // Hashes that are not routes (an in-page anchor) leave the run alone.
    if (id || location.hash === '' || location.hash === '#/') runId = id;
  }

  function submit(event) {
    event.preventDefault();
    void search();
  }

  async function search() {
    const q = query.trim();
    if (!q || starting) return;
    optionsOpen = false;
    starting = true;
    error = '';
    try {
      const input = { query: q, answer };
      if (language) input.language = language;
      const id = await startSearch(input);
      const url = new URL(location.href);
      url.hash = `#/run/${encodeURIComponent(id)}`;
      if (url.searchParams.has('q')) {
        // Consume an address-bar query so refreshing or navigating back does
        // not start a second run.
        url.searchParams.delete('q');
        history.replaceState(history.state, '', url);
        runId = id;
      } else {
        location.hash = url.hash;
      }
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

<a class="skip-link" href="#main-content" onclick={(event) => { event.preventDefault(); const main = document.getElementById('main-content'); main?.focus(); main?.scrollIntoView({ block: 'start' }); }}>{runId ? 'Aller aux résultats' : 'Aller au contenu'}</a>
<header class="app-header" class:home={!runId}>
  <a class="brand" href="#/" onclick={() => (query = '')} aria-label="bapsearch — Nouvelle recherche"><img src="/logo-header.webp" alt="" width="88" height="88" /><span>bapsearch</span></a>
  <form onsubmit={submit} role="search"><label class="query-field"><span class="sr-only">Recherche</span><input type="search" name="q" bind:value={query} placeholder="Rechercher, ou poser une question" autocomplete="off" /></label><button class="search-submit" type="submit" disabled={starting || !query.trim()}><span>{starting ? 'Recherche…' : 'Chercher'}</span><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 12h16m-6-6 6 6-6 6" /></svg></button></form>
  <div class="header-tools"><button class="link history-trigger" type="button" onclick={() => (showHistory = !showHistory)} aria-expanded={showHistory}>Historique</button><details class="toolbar-options" bind:open={optionsOpen}><summary><span class="desktop-label">Options</span><span class="mobile-label">Menu</span></summary><div class="options"><label><input type="checkbox" bind:checked={answer} /> Réponse citée</label><label>Langue<select bind:value={language}><option value="">Par défaut</option><option value="fr">Français</option><option value="en">Anglais</option><option value="auto">Automatique</option></select></label><button class="link mobile-history" type="button" onclick={() => { optionsOpen = false; showHistory = true; }}>Historique des recherches</button></div></details></div>
  {#if error}<p class="error header-error" role="alert">{error}</p>{/if}
</header>
{#if showHistory}<History onopen={openRun} onclose={() => (showHistory = false)} />{/if}
<main id="main-content" tabindex="-1">
  {#if runId}{#key runId}<RunView id={runId} {onInput} onopen={openRun} />{/key}
  {:else}<section class="home-intro"><h1>Rechercher, ou poser une question.</h1><p>Les résultats d’abord. Une réponse citée à partir des pages lues.</p><button type="button" class="link" onclick={() => (showHistory = true)}>Retrouver une recherche</button></section>{/if}
</main>
