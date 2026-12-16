<script>
  import { onDestroy, tick } from 'svelte';
  import { summaryState } from '../lib/presentation.js';
  import { Run, cancelRun, concludeRun, getFeedback, reformulationReason, sendFeedback, startResearch } from '../lib/run.svelte.js';
  import Answer from './Answer.svelte';
  import Results from './Results.svelte';
  import Details from './Details.svelte';
  import Research from './Research.svelte';

  let { id, onInput, onopen } = $props();

  // The parent keys this component on the run id: a new id is a new
  // component, so reading id once is right.
  // svelte-ignore state_referenced_locally
  const run = new Run(id);
  run.open();
  onDestroy(() => run.close());

  // Feedback already given on this run (reopened from the history): the
  // last value given for a target wins.
  let feedback = $state({});
  let feedbackError = $state('');
  // svelte-ignore state_referenced_locally
  getFeedback(id).then((list) => {
    for (const f of list) feedback[feedbackKey(f)] = f.value;
  }).catch((e) => { feedbackError = `Historique des avis indisponible : ${e.message}`; });

  function feedbackKey(f) {
    if (f.target === 'answer') return 'answer';
    if (f.target === 'passage') return `passage:${f.index}@${f.url}`;
    return `${f.target}:${f.url}`;
  }

  // give records feedback; giving the same value again withdraws it (0).
  async function give(f) {
    const key = feedbackKey(f);
    const value = feedback[key] === f.value && f.target !== 'open' ? 0 : f.value;
    const before = feedback[key];
    if (f.target !== 'open') feedback[key] = value;
    try {
      await sendFeedback(id, { ...f, value });
      feedbackError = '';
    } catch (e) {
      if (f.target !== 'open') feedback[key] = before;
      feedbackError = `retour non enregistré : ${e.message}`;
    }
  }

  // The source a user opens is a signal of its own (implicit feedback).
  function opened(url) {
    give({ target: 'open', url, value: 0 });
  }

  $effect(() => {
    if (run.input?.query) onInput?.(run.input);
  });

  let researchError = $state('');
  async function research() {
    researchError = '';
    try {
      const input = { query: run.input.query, from: id };
      if (run.input.language) input.language = run.input.language;
      onopen(await startResearch(input));
    } catch (e) {
      researchError = e.message;
    }
  }

  const elapsed = $derived.by(() => {
    if (!run.started) return '';
    const end = run.ended ? new Date(run.ended) : null;
    if (!end) return '';
    return `${((end - new Date(run.started)) / 1000).toFixed(1)} s`;
  });
  let selectedKey = $state('');
  let selectedRef = $state(null);
  let mobileSummaryOpen = $state(false);
  let resultsComponent;
  const wantsAnswer = $derived(Boolean(run.input.answer || run.kind === 'research'));
  const summary = $derived(summaryState(run));
  const selected = $derived.by(() => {
    if (selectedKey) return run.passages[selectedKey] || selectedRef;
    const source = run.budget?.sources?.[0];
    if (source && run.passages[`${source.index}@${source.url}`]) return run.passages[`${source.index}@${source.url}`];
    return run.ranked.find((p) => p.passage)?.passage || Object.values(run.passages)[0];
  });
  const selectedSource = $derived(run.budget?.sources?.find((s) => s.url === selected?.url && s.index === selected?.index));
  async function selectPassage(p) {
    if (!p) return;
    selectedRef = p;
    selectedKey = `${p.index}@${p.url}`;
    if (window.matchMedia('(max-width: 950px)').matches) {
      mobileSummaryOpen = false;
      await tick();
      await resultsComponent?.reveal(p);
    }
  }
  function selectCitation(n) { selectPassage(run.sourcesByN[n]); }
</script>

<section class="run">
  {#if wantsAnswer}
    <details class="mobile-summary" bind:open={mobileSummaryOpen} data-state={summary.state}>
      <summary aria-label={`${summary.label} — ${mobileSummaryOpen ? 'Replier' : 'Déplier'}`}><span class="summary-state" role="status" aria-live="polite">{summary.label}</span><span class="summary-toggle">{mobileSummaryOpen ? 'Replier' : run.answer ? 'Lire' : 'Voir'}</span></summary>
      <div class="mobile-answer"><Answer {run} {feedback} {give} {opened} onselect={selectCitation} prefix="mobile" />
        {#if run.error}<p class="error">{run.error}</p>{/if}
        {#if run.unanswered && !run.running}<button type="button" onclick={research}>Recherche approfondie</button>{#if researchError}<p class="error">{researchError}</p>{/if}{/if}
      </div>
    </details>
  {/if}
  <div class="workspace">
    <section class="results-pane" aria-label="Résultats de recherche">
      <div class="results-heading"><h1>Résultats de recherche</h1><span>{run.results.length} résultat{run.results.length !== 1 ? 's' : ''}</span></div>
  <div class="status" class:finished={!run.running && !run.error}>
    <span class="phase" class:busy={run.running} class:bad={run.status === 'failed' || run.status === 'lost'}>
      {run.phase}
    </span>
    {#if elapsed}<span class="muted">{elapsed}</span>{/if}
    {#if run.running && run.gathering && !run.concluding}
      {#if run.input.answer || run.kind === 'research'}
        <button type="button" class="link" onclick={() => concludeRun(id)}
          title="arrêter de chercher et écrire la réponse avec ce qui a déjà été trouvé">arrêter et répondre</button>
      {:else}
        <button type="button" class="link" onclick={() => concludeRun(id)}
          title="arrêter de lire les pages et garder ce qui a déjà été lu et classé">arrêter la lecture</button>
      {/if}
    {/if}
    {#if run.running}
      <button type="button" class="link" onclick={() => cancelRun(id)}>annuler</button>
    {/if}
    {#if run.error}<span class="error">{run.error}</span>{/if}
  </div>

  {#if run.reformulation}
    {@const r = run.reformulation}
    <p class="muted small">
      {reformulationReason[r.reason] || r.reason} :
      {#if !r.done}
        écriture d’autres requêtes…
      {:else if r.error}
        pas d’autres requêtes ({r.error}).
      {:else}
        nouvelle recherche avec {r.queries.map((q) => `« ${q} »`).join(', ')}.
      {/if}
    </p>
  {/if}

  {#if run.kind === 'research'}
    <Research {run} />
  {/if}

      <Results bind:this={resultsComponent} {run} {feedback} {give} {opened} {selected} onselect={selectPassage} />
      <Details {run} {feedback} {give} />
      {#if feedbackError}<p class="error" role="alert">{feedbackError}</p>{/if}
    </section>
    <aside class="reading" aria-label="Passage sélectionné"><div class="reading-inner">
      <h2 class="reading-heading">Passage sélectionné</h2>
      {#if selected}
        <article class="selected-passage"><h3>{selected.title || selected.url}</h3><div class="passage-origin">{#if selectedSource}<span class="source-number">{selectedSource.n}</span>{/if}<a href={selected.url} target="_blank" rel="noopener noreferrer" onclick={() => opened(selected.url)}>{new URL(selected.url).hostname}</a></div>
        {#if selected.section?.length}<p class="muted small">{selected.section.join(' › ')}</p>{/if}{#if selected.body}<!-- svelte-ignore a11y_no_noninteractive_tabindex (keyboard users must be able to scroll this bounded text) -->
        <blockquote role="region" tabindex="0" aria-label="Texte du passage sélectionné">{selected.body}</blockquote>{:else}<p class="passage-placeholder">Le texte de ce passage n’est pas disponible dans le journal.</p>{/if}
        <span class="thumbs small" role="group" aria-label="Ce passage est-il utile ?"><button type="button" class:on={feedback[`passage:${selected.index}@${selected.url}`] === 1} onclick={() => give({ target: 'passage', url: selected.url, index: selected.index, value: 1 })}>Utile</button><button type="button" class:on={feedback[`passage:${selected.index}@${selected.url}`] === -1} onclick={() => give({ target: 'passage', url: selected.url, index: selected.index, value: -1 })}>Inutile</button></span></article>
      {:else}<p class="passage-placeholder">{run.running ? 'Les passages apparaîtront après la lecture des premières pages.' : 'Aucun passage disponible. Les résultats restent consultables.'}</p>{/if}
      {#if wantsAnswer}<section class="desktop-answer"><h2>Synthèse citée</h2><Answer {run} {feedback} {give} {opened} onselect={selectCitation} prefix="desktop" />
  {#if run.unanswered && run.kind === 'search' && !run.running}
    <aside class="offer">
      <p>
        {#if run.none}
          Aucun passage lu ne répond à la question.
        {:else if run.coverage?.answered === 'no'}
          La réponse ne répond pas à la question{run.coverage.missing ? ` : ${run.coverage.missing}` : '.'}
        {:else}
          Réponse partielle{run.coverage?.missing ? ` : il manque ${run.coverage.missing}` : '.'}
        {/if}
      </p>
      <button type="button" onclick={research}>Recherche approfondie</button>
      <span class="muted">découpe la question, cherche chaque partie, synthétise</span>
      {#if researchError}<p class="error">{researchError}</p>{/if}
    </aside>
  {/if}



</section>{/if}
    </div></aside>
  </div>
</section>
