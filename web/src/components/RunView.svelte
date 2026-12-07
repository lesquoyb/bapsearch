<script>
  import { onDestroy } from 'svelte';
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
  });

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
</script>

<section class="run" aria-busy={run.running}>
  <div class="status">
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

  {#if run.input.answer || run.kind === 'research'}
    <Answer {run} {feedback} {give} {opened} />
  {/if}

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

  {#if feedbackError}<p class="error">{feedbackError}</p>{/if}

  <Results {run} {feedback} {give} {opened} />
  <Details {run} {feedback} {give} />
</section>
