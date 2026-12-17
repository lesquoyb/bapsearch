<script>
  import { useI18n } from '../lib/i18n-context.js';

  const { t } = useI18n();
  import { render, escapeHTML } from '../lib/markdown.js';

  let { run, feedback, give, opened, onselect, prefix = 'answer' } = $props();

  const html = $derived(render(run.answer, run.sourcesByN, (number) => t('missingCitation', { number })).replace(/href="#source-(\d+)"/g, (_, n) => `href="#${escapeHTML(prefix)}-source-${n}"`));
  const cited = $derived(new Set(run.cited));
  let highlighted = $state(0);

  // Citations are links to #source-N, which would change the route: scroll
  // to the source instead, and light it up.
  function onclick(event) {
    const link = event.target.closest('a.cite');
    if (!link) return;
    event.preventDefault();
    const n = Number(link.dataset.n);
    highlighted = n;
    if (onselect) { onselect(n); return; }
    document.getElementById(`${prefix}-source-${n}`)?.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
  }

  function host(url) {
    try {
      return new URL(url).hostname.replace(/^www\./, '');
    } catch {
      return url;
    }
  }

</script>

<article class="answer">
  {#if run.none}
    <p class="none">
      {t('noAnswer', { reason: t(run.none.reason === 'no passage was read' ? 'noPagesRead' : 'noRelevantPassages') })}
    </p>
    {#if run.none.best}
      <p class="muted">
        {t('closestSource')} <a href={run.none.best.url} target="_blank" rel="noopener noreferrer" onclick={() => opened(run.none.best.url)}
          >{run.none.best.title || host(run.none.best.url)}</a
        >
      </p>
    {/if}
  {:else if run.answer}
    <!-- render() escapes all text and writes only its own tags. -->
    <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
    <div class="markdown" {onclick}>{@html html}</div>
  {:else if run.reasoning && run.running}
    <p class="muted">{t('modelThinking')}</p>
  {:else if run.budget && run.running}
    <p class="muted">
      {(run.serverStatus ? t(`server.${run.serverStatus}`) ?? run.serverStatus : t('modelReading'))}
      {#if run.budget.read_tokens_per_s && run.budget.read_tokens}
        {t('estimatedWait', { seconds: Math.max(1, Math.round(run.budget.read_tokens / run.budget.read_tokens_per_s)) })}
      {/if}
    </p>
  {:else if run.running}
    <p class="muted">{t('waitingForAnswer')}</p>
  {/if}

  {#if run.answerDone || run.coverage}
    <footer class="answer-meta">
      {#if run.coverage}
        <span class="coverage {run.coverage.answered}">{t(`coverage.${run.coverage.answered}`) ?? run.coverage.answered}</span>
      {:else if run.coverageError}
        <span class="muted" title={typeof run.coverageError === 'string' ? run.coverageError : undefined}>{t('coverageUnavailable')}</span>
      {/if}
      {#if run.answerDone?.invalid?.length}
        <span class="error">{t('missingCitations', { numbers: run.answerDone.invalid.join(', ') })}</span>
      {/if}
      {#if run.answerDone}
        {#if run.input.model}<span class="muted" title={t('generatorModel')}>{run.input.model}</span>{/if}
        <span class="muted">
          {t('answerTiming', { first: (run.answerDone.first_token_ms / 1000).toFixed(1), total: (run.answerDone.duration_ms / 1000).toFixed(1) })}
        </span>
        <span class="thumbs" role="group" aria-label={t('answerFeedback')}>
          <button type="button" class:on={feedback.answer === 1} aria-pressed={feedback.answer === 1} onclick={() => give({ target: 'answer', value: 1 })} title={t('goodAnswer')}>{t('helpful')}</button>
          <button type="button" class:on={feedback.answer === -1} aria-pressed={feedback.answer === -1} onclick={() => give({ target: 'answer', value: -1 })} title={t('badAnswer')}>{t('notHelpful')}</button>
        </span>
      {/if}
    </footer>
  {/if}

  {#if run.budget?.sources?.length}
    <details class="answer-sources"><summary>{t('answerSources', { count: run.budget.sources.length })}</summary><ol class="sources">
      {#each run.budget.sources as s (s.n)}
        <li id="{prefix}-source-{s.n}" class:cited={cited.has(s.n)} class:highlighted={highlighted === s.n}>
          <span class="n">{s.n}</span>
          <div>
            <a href={s.url} target="_blank" rel="noopener noreferrer" onclick={() => opened(s.url)}>{s.title || host(s.url)}</a>
            {#if s.section?.length}<span class="muted"> — {s.section.join(' › ')}</span>{/if}
            <div class="muted small">{host(s.url)} · {s.by} {s.score.toFixed(2)}{s.relevant === false ? ` · ${t('irrelevant')}` : ''}</div>
          </div>
          <!-- Each [n] is one passage: the label goes to (question, passage). -->
          <span class="thumbs small" role="group" aria-label={t('passageFeedback')}>
            <button type="button" class:on={feedback[`passage:${s.index}@${s.url}`] === 1} onclick={() => give({ target: 'passage', url: s.url, index: s.index, value: 1 })} title={t('goodPassage')}>{t('helpful')}</button>
            <button type="button" class:on={feedback[`passage:${s.index}@${s.url}`] === -1} onclick={() => give({ target: 'passage', url: s.url, index: s.index, value: -1 })} title={t('badPassage')}>{t('notHelpful')}</button>
          </span>
        </li>
      {/each}
    </ol></details>
  {/if}
</article>
