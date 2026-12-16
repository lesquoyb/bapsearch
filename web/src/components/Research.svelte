<script>
  import { useI18n } from '../lib/i18n-context.js';

  const { t } = useI18n();
  // The advanced mode's plan, live: each sub-question with its state.
  let { run } = $props();

</script>

{#if run.subquestions.length}
  <section class="research">
    <h3>{t('subquestions')}</h3>
    <ol>
      {#each run.subquestions as s (s.id)}
        <li class="sub {s.state}">
          <span>{s.question}</span>
          <span class="badge">{t(`researchState.${s.state}`) ?? s.state}</span>
          {#if s.after?.length && s.state === 'waiting'}
            <div class="muted small">{t('afterSubquestion', { numbers: s.after.join(', ') })}</div>
          {/if}
          {#if s.planned}
            <div class="muted small">{t('plannedQuery', { query: s.planned })}</div>
          {/if}
          {#if s.queries?.length > 1}
            <div class="muted small">{t('researchQueries', { queries: s.queries.join(' · ') })}</div>
          {/if}
          {#if s.missing && s.state !== 'answered'}
            <div class="muted small">{t('missing', { details: s.missing })}</div>
          {/if}
        </li>
      {/each}
    </ol>
    {#if run.rounds.length}
      <p class="muted small">{t('researchRounds', { count: run.rounds.length })}</p>
    {/if}
    {#if run.researchDone}
      <p class="muted small">
        {t(`researchStop.${run.researchDone.stopped}`) ?? run.researchDone.stopped} · {t('researchPassages', { count: run.researchDone.passages })}
      </p>
    {/if}
  </section>
{:else if run.running}
  <p class="muted">{t('planning')}</p>
{/if}
