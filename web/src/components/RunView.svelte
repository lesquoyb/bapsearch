<script>
  import { useI18n } from '../lib/i18n-context.js';

  const { t } = useI18n();
  import { onDestroy, tick, untrack } from 'svelte';
  import { citedSources, summaryState } from '../lib/presentation.js';
  import { Run, cancelRun, concludeRun, getFeedback, sendFeedback, startResearch } from '../lib/run.svelte.js';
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
  }).catch((e) => { feedbackError = { key: 'feedbackHistoryError', detail: e.message }; });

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
      feedbackError = { key: 'feedbackSaveError', detail: e.message };
    }
  }

  // The source a user opens is a signal of its own (implicit feedback).
  function opened(url) {
    give({ target: 'open', url, value: 0 });
  }

  $effect(() => {
    const input = run.input;
    if (input?.query) untrack(() => onInput?.(input));
  });

  let researchError = $state('');
  async function research() {
    researchError = '';
    try {
      const input = { query: run.input.query, from: id };
      if (run.input.language) input.language = run.input.language;
      if (run.input.model) input.model = run.input.model;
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
  let passageHeading = $state();
  const wantsAnswer = $derived(Boolean(run.input.answer || run.kind === 'research'));
  const runError = $derived(run.error || (run.errorKey ? t(run.errorKey) : ''));
  const summary = $derived(summaryState(run, t));
  const citations = $derived(citedSources(run));
  const selected = $derived.by(() => {
    if (selectedKey) return run.passages[selectedKey] || selectedRef;
    if (wantsAnswer) {
      const source = citations[0];
      return source && (run.passages[`${source.index}@${source.url}`] || source);
    }
    return run.ranked.find((p) => p.passage && p.relevant !== false)?.passage;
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
    } else {
      await tick();
      passageHeading?.focus({ preventScroll: true });
      passageHeading?.scrollIntoView({ block: 'nearest' });
    }
  }
  function selectCitation(n) { selectPassage(run.sourcesByN[n]); }

  function showMobileSummary(event) {
    const panel = event.currentTarget;
    if (panel.open && panel.getBoundingClientRect().top < 0) panel.scrollIntoView({ block: 'start' });
  }
</script>

<section class="run">
  {#if wantsAnswer}
    <details class="mobile-summary" bind:open={mobileSummaryOpen} data-state={summary.state} ontoggle={showMobileSummary}>
      <summary aria-label={`${summary.label} — ${mobileSummaryOpen ? t('collapse') : t('expand')}`}><span class="summary-state" role="status" aria-live="polite">{summary.label}</span><span class="summary-toggle">{mobileSummaryOpen ? t('collapse') : run.answer ? t('readAnswer') : t('view')}</span></summary>
      <div class="mobile-answer"><Answer {run} {citations} {feedback} {give} {opened} onselect={selectCitation} prefix="mobile" />
        {#if runError}<p class="error">{runError}</p>{/if}
        {#if run.unanswered && !run.running}<button type="button" onclick={research}>{t('deepResearch')}</button>{#if researchError}<p class="error">{researchError}</p>{/if}{/if}
      </div>
    </details>
  {/if}
  <div class="workspace">
    <section class="results-pane" aria-label={t('results')}>
      <div class="results-heading"><h1>{t('results')}</h1><span>{t('resultCount', { count: run.results.length })}</span></div>
  <div class="status" class:finished={!run.running && !runError}>
    <span class="phase" class:busy={run.running} class:bad={run.status === 'failed' || run.status === 'lost'}>
      {run.phase(t)}
    </span>
    {#if elapsed}<span class="muted">{elapsed}</span>{/if}
    {#if run.running && run.gathering && !run.concluding}
      {#if run.input.answer || run.kind === 'research'}
        <button type="button" class="link" onclick={() => concludeRun(id)}
          title={t('stopAndAnswerTitle')}>{t('stopAndAnswer')}</button>
      {:else}
        <button type="button" class="link" onclick={() => concludeRun(id)}
          title={t('stopReadingTitle')}>{t('stopReading')}</button>
      {/if}
    {/if}
    {#if run.running}
      <button type="button" class="link" onclick={() => cancelRun(id)}>{t('cancel')}</button>
    {/if}
    {#if runError}<span class="error">{runError}</span>{/if}
  </div>

  {#if run.reformulation}
    {@const r = run.reformulation}
    <p class="muted small">
      {t(`reformulation.${r.reason}`) ?? r.reason} :
      {#if !r.done}
        {t('reformulating')}
      {:else if r.error}
        {t('noReformulation', { detail: r.error })}
      {:else}
        {t('reformulated', { queries: r.queries.join(', ') })}
      {/if}
    </p>
  {/if}

  {#if run.kind === 'research'}
    <Research {run} />
  {/if}

      <Results bind:this={resultsComponent} {run} {feedback} {give} {opened} {selected} onselect={selectPassage} />
      <Details {run} {feedback} {give} />
      {#if feedbackError}<p class="error" role="alert">{t(feedbackError.key, feedbackError)}</p>{/if}
    </section>
    <aside class="reading" aria-label={wantsAnswer ? t('answerHeading') : t('selectedPassage')}>
      {#if wantsAnswer}<section class="desktop-answer"><h2>{t('answerHeading')}</h2><Answer {run} {citations} {feedback} {give} {opened} onselect={selectCitation} prefix="desktop" />
  {#if run.unanswered && run.kind === 'search' && !run.running}
    <aside class="offer">
      {#if run.coverage}
      <p>
        {#if run.coverage.answered === 'no'}
          {t('answerInsufficient')}
        {:else}
          {t('answerPartial')}
        {/if}
        {#if run.coverage.missing} {t('missing', { details: run.coverage.missing })}{/if}
      </p>
      {/if}
      <button type="button" onclick={research}>{t('deepResearch')}</button>
      <span class="muted">{t('deepResearchHint')}</span>
      {#if researchError}<p class="error">{researchError}</p>{/if}
    </aside>
  {/if}



</section>{/if}
      {#if selected}
        <section class="selected-passage">
          <h2 class="reading-heading" tabindex="-1" bind:this={passageHeading}>{t('selectedPassage')}</h2>
          <h3>{selected.title || selected.url}</h3>
          <div class="passage-origin">{#if selectedSource}<span class="source-number">{selectedSource.n}</span>{/if}<a href={selected.url} target="_blank" rel="noopener noreferrer" onclick={() => opened(selected.url)}>{new URL(selected.url).hostname}</a></div>
          {#if selected.section?.length}<p class="muted small">{selected.section.join(' › ')}</p>{/if}
          {#if selected.body}<blockquote>{selected.body}</blockquote>{:else}<p class="passage-placeholder">{t('passageNotStored')}</p>{/if}
          <div class="feedback-control"><span>{t('passageFeedback')}</span><span class="thumbs small" role="group" aria-label={t('passageFeedback')}>
            <button type="button" class:on={feedback[`passage:${selected.index}@${selected.url}`] === 1} aria-pressed={feedback[`passage:${selected.index}@${selected.url}`] === 1} onclick={() => give({ target: 'passage', url: selected.url, index: selected.index, value: 1 })}>{t('helpful')}</button>
            <button type="button" class:on={feedback[`passage:${selected.index}@${selected.url}`] === -1} aria-pressed={feedback[`passage:${selected.index}@${selected.url}`] === -1} onclick={() => give({ target: 'passage', url: selected.url, index: selected.index, value: -1 })}>{t('notHelpful')}</button>
          </span></div>
        </section>
      {:else if !wantsAnswer}<p class="passage-placeholder">{run.running ? t('waitingForPassages') : t('noPassages')}</p>{/if}
    </aside>
  </div>
</section>
