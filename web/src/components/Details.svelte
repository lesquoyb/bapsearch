<script>
  import { useI18n } from '../lib/i18n-context.js';

  const { t } = useI18n();
  let { run, feedback, give } = $props();

  // The ranking can hold hundreds of passages: show them a page at a time.
  const page = 20;
  let shown = $state(page);

</script>

<details class="details">
  <summary>{t('details')}</summary>

  {#if run.engines.length}
    <h3>{t('engines')}</h3>
    <ul class="plain small">
      {#each run.engines as e (e.engine)}
        <li>{t('engineTiming', { engine: e.engine, count: e.results, seconds: (e.duration_ns / 1e9).toFixed(1) })}{e.error ? ` — ${e.error}` : ''}</li>
      {/each}
    </ul>
  {/if}

  {#if run.reformulation?.engines?.length}
    <h3>{t('enginesReformulated')}</h3>
    <ul class="plain small">
      {#each run.reformulation.engines as e (e.engine)}
        <li>{t('engineTiming', { engine: e.engine, count: e.results, seconds: (e.duration_ns / 1e9).toFixed(1) })}{e.error ? ` — ${e.error}` : ''}</li>
      {/each}
    </ul>
  {/if}

  {#if run.pagesDone}
    <h3>{t('pages')}</h3>
    <p class="small">
{t('pagesRead', run.pagesDone)}
      {#if run.pagesDone.abandoned}{t('pagesAbandoned', { count: run.pagesDone.abandoned })}{/if}
    </p>
  {/if}

  {#if run.budget}
    {@const b = run.budget}
    <h3>{t('answerBudget')}</h3>
    <p class="small">
      {t(`budgetMode.${b.mode}`) ?? b.mode}{b.mode_reason ? ` (${b.mode_reason})` : ''} · {t('budgetTokens', { context: b.context_tokens, prompt: b.prompt_tokens, reserve: b.reserve_tokens })}{#if !b.exact} {t('estimated')}{/if} · {t('budgetSources', { count: b.sources.length, ranked: b.ranked })}
      {#if b.irrelevant}{t('budgetIrrelevant', { count: b.irrelevant })}{/if}
      {#if b.unjudged}{t('budgetUnjudged', { count: b.unjudged })}{/if}
      {#if b.no_room}{t('budgetNoRoom', { count: b.no_room })}{/if}
      {#if b.no_time}{t('budgetNoTime', { count: b.no_time, rate: Math.round(b.read_tokens_per_s) })}{/if}
    </p>
  {/if}

  {#if run.rankErrors.length}
    <h3>{t('rankingHeading')}</h3>
    <ul class="plain small error">
      {#each run.rankErrors as e, i (i)}<li>{e.ranker} : {e.error}</li>{/each}
    </ul>
  {/if}

  {#if run.ranking}
    <h3>
      {t('rankedPassages', { count: run.ranking.ranking.length })}
      {#if run.ranking.refined} · {t('refinedPassages', { count: run.ranking.refined })}{/if}
      {#if run.ranking.unrefined} · {t('unrefinedPassages', { count: run.ranking.unrefined })}{/if}
    </h3>
    <ol class="passages">
      {#each run.ranked.slice(0, shown) as p (`${p.index}@${p.url}`)}
        {@const key = `passage:${p.index}@${p.url}`}
        <li class:irrelevant={p.relevant === false}>
          <div class="small muted">
            {p.by} {p.score.toFixed(2)}{p.relevant === true ? ` · ${t('relevant')}` : p.relevant === false ? ` · ${t('irrelevant')}` : ''} ·
            <a href={p.url} target="_blank" rel="noopener noreferrer">{p.passage?.title || p.url}</a>
            {#if p.passage?.section?.length} — {p.passage.section.join(' › ')}{/if}
          </div>
          {#if p.passage}<p class="passage-body">{p.passage.body}</p>{/if}
          <span class="thumbs small" role="group" aria-label={t('passageFeedback')}>
            <button type="button" class:on={feedback[key] === 1} onclick={() => give({ target: 'passage', url: p.url, index: p.index, value: 1 })}>{t('helpful')}</button>
            <button type="button" class:on={feedback[key] === -1} onclick={() => give({ target: 'passage', url: p.url, index: p.index, value: -1 })}>{t('notHelpful')}</button>
          </span>
        </li>
      {/each}
    </ol>
    {#if run.ranked.length > shown}
      <button type="button" class="link" onclick={() => (shown += page)}>{t('morePassages', { count: Math.min(page, run.ranked.length - shown) })}</button>
    {/if}
  {/if}

  {#if run.reasoning}
    <h3>{t('modelReasoning')}</h3>
    <pre class="small">{run.reasoning}</pre>
  {/if}

  <p class="small muted">{t('runEvents', { id: run.id, count: run.lastSeq })}</p>
</details>
