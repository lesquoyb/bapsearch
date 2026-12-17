<script>
  import { onMount } from 'svelte';
  import { locales, normalizeLocale, translate } from './lib/i18n.js';
  import { provideI18n } from './lib/i18n-context.js';
  import RunView from './components/RunView.svelte';
  import History from './components/History.svelte';
  import Admin from './components/Admin.svelte';
  import MCPAccess from './components/MCPAccess.svelte';
  import { listModels, startSearch } from './lib/run.svelte.js';
  import { readMCPToken } from './lib/mcp-token.js';

  // The route lives in the hash (#/run/<id>), so a reload or a shared link
  // reopens the run, replayed from the server's journal.
  function parseRoute() {
    const m = location.hash.match(/^#\/run\/([^/?#]+)/);
    return m ? decodeURIComponent(m[1]) : '';
  }

  let runId = $state(parseRoute());
  let page = $state(settingsPage());
  let query = $state('');
  let answer = $state(localStorage.getItem('bapsearch.answer') !== 'false');
  let language = $state(localStorage.getItem('bapsearch.language') || '');
  let locale = $state(normalizeLocale(localStorage.getItem('bapsearch.locale')));
  const t = (key, values) => translate(locale, key, values);
  provideI18n({ t, get locale() { return locale; } });
  let starting = $state(false);
  let error = $state('');
  let showHistory = $state(false);
  let optionsOpen = $state(false);
  let model = $state('');
  let defaultModel = $state('');
  let modelOptions = $state([]);
  let modelsLoading = $state(false);
  let modelsUnavailable = $state(false);
  let canAdmin = $state(false);
  let hasMCPAccess = $state(false);

  $effect(() => localStorage.setItem('bapsearch.answer', String(answer)));
  $effect(() => localStorage.setItem('bapsearch.language', language));
  $effect(() => {
    localStorage.setItem('bapsearch.locale', locale);
    document.documentElement.lang = locale;
  });

  onMount(() => {
    if (page !== 'mcp') void checkMCPAccess();
    const url = new URL(location.href);
    const initialQuery = url.searchParams.get('q')?.trim();
    if (!page && !runId && initialQuery) {
      query = initialQuery;
      void search();
    }
  });

  function settingsPage() {
    if (location.hash === '#/admin') return 'admin';
    if (location.hash === '#/account/mcp') return 'mcp';
    return '';
  }

  async function checkMCPAccess() {
    try {
      hasMCPAccess = (await readMCPToken()).available;
    } catch {
      hasMCPAccess = false;
    }
  }

  function onHashChange() {
    page = settingsPage();
    if (page) {
      showHistory = false;
      optionsOpen = false;
    }
    const id = parseRoute();
    // Hashes that are not routes (an in-page anchor) leave the run alone.
    if (id || location.hash === '' || location.hash === '#/') runId = id;
  }

  function submit(event) {
    event.preventDefault();
    void search();
  }

  async function loadModels() {
    if (modelsLoading) return;
    modelsLoading = true;
    modelsUnavailable = false;
    try {
      const catalog = await listModels();
      defaultModel = catalog.default;
      canAdmin = catalog.can_admin;
      if (catalog.available) {
        modelOptions = catalog.models.filter((option) => option.id !== defaultModel);
      } else {
        modelsUnavailable = true;
      }
    } catch {
      modelsUnavailable = true;
    } finally {
      modelsLoading = false;
    }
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
      if (model) input.model = model;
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

<a class="skip-link" href="#main-content" onclick={(event) => { event.preventDefault(); const main = document.getElementById('main-content'); main?.focus(); main?.scrollIntoView({ block: 'start' }); }}>{runId && !page ? t('skipResults') : t('skipContent')}</a>
{#if page}
  <header class="app-header admin-header">
    <a class="brand" href="#/" aria-label={t('newSearch')}><img src="/logo-header.webp" alt="" width="88" height="88" /><span>bapsearch</span></a>
    <a class="admin-back" href="#/">{t('backToSearch')}</a>
  </header>
{:else}
<header class="app-header" class:home={!runId}>
  <a class="brand" href="#/" onclick={() => (query = '')} aria-label={t('newSearch')}><img src="/logo-header.webp" alt="" width="88" height="88" /><span>bapsearch</span></a>
  <form onsubmit={submit} role="search"><label class="query-field"><span class="sr-only">{t('searchField')}</span><input type="search" name="q" bind:value={query} placeholder={t('searchPlaceholder')} autocomplete="off" /></label><button class="search-submit" type="submit" disabled={starting || !query.trim()}><span>{starting ? t('searching') : t('search')}</span><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 12h16m-6-6 6 6-6 6" /></svg></button></form>
  <div class="header-tools">
    <button class="link history-trigger" type="button" onclick={() => (showHistory = !showHistory)} aria-expanded={showHistory}>{t('history')}</button>
    <details class="toolbar-options" bind:open={optionsOpen} ontoggle={(event) => { if (event.currentTarget.open) { void loadModels(); if (!hasMCPAccess) void checkMCPAccess(); } }}>
      <summary><span class="desktop-label">{t('options')}</span><span class="mobile-label">{t('menu')}</span></summary>
      <div class="options">
        <label><input type="checkbox" bind:checked={answer} /> {t('citedAnswer')}</label>
        <div class="model-option">
          <label for="generator-model">{t('generatorModel')}</label>
          <select id="generator-model" bind:value={model}>
            <option value="">{defaultModel ? t('defaultModelNamed', { model: defaultModel }) : t('default')}</option>
            {#if model && !modelOptions.some((option) => option.id === model)}
              <option value={model} disabled>{model}</option>
            {/if}
            {#each modelOptions as option (option.id)}
              <option value={option.id}>{option.name || option.id}</option>
            {/each}
          </select>
          {#if modelsLoading || modelsUnavailable}
            <span class="small muted" role="status">{t(modelsLoading ? 'modelsLoading' : 'modelsUnavailable')}</span>
          {/if}
        </div>
        <label>
          {t('searchLanguage')}
          <select bind:value={language}>
            <option value="">{t('default')}</option>
            <option value="fr">{t('french')}</option>
            <option value="en">{t('english')}</option>
            <option value="auto">{t('automatic')}</option>
          </select>
        </label>
        <label>
          {t('interfaceLanguage')}
          <select bind:value={locale}>
            {#each Object.entries(locales) as [code, name] (code)}<option value={code} lang={code}>{name}</option>{/each}
          </select>
        </label>
        <button class="link mobile-history" type="button" onclick={() => { optionsOpen = false; showHistory = true; }}>{t('searchHistory')}</button>
        {#if hasMCPAccess}<a class="admin-entry" href="#/account/mcp">{t('mcpAccess')}</a>{/if}
        {#if canAdmin}<a class="admin-entry" href="#/admin">{t('administration')}</a>{/if}
      </div>
    </details>
  </div>
  {#if error}<p class="error header-error" role="alert">{error}</p>{/if}
</header>
{/if}
{#if showHistory}<History onopen={openRun} onclose={() => (showHistory = false)} />{/if}
<main id="main-content" tabindex="-1">
  {#if page === 'admin'}<Admin />
  {:else if page === 'mcp'}<MCPAccess />
  {:else if runId}{#key runId}<RunView id={runId} {onInput} onopen={openRun} />{/key}
  {:else}<section class="home-intro"><h1>{t('homeTitle')}</h1><p>{t('homeDescription')}</p><button type="button" class="link" onclick={() => (showHistory = true)}>{t('findSearch')}</button></section>{/if}
</main>
