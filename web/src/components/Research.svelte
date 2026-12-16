<script>
  // The advanced mode's plan, live: each sub-question with its state.
  let { run } = $props();

  const stoppedLabel = {
    covered: 'recherche terminée',
    rounds: 'arrêt : nombre de tours atteint',
    deadline: 'arrêt : temps de recherche écoulé',
    'no new query': 'arrêt : aucune nouvelle requête à essayer',
    asked: 'arrêt demandé : réponse avec ce qui a été trouvé',
  };

  const stateLabel = {
    pending: 'en attente',
    waiting: 'attend une réponse',
    searching: 'recherche…',
    answered: 'couverte',
    partly: 'partielle',
    unanswered: 'non couverte',
    failed: 'échec',
  };
</script>

{#if run.subquestions.length}
  <section class="research">
    <h3>Sous-questions</h3>
    <ol>
      {#each run.subquestions as s (s.id)}
        <li class="sub {s.state}">
          <span>{s.question}</span>
          <span class="badge">{stateLabel[s.state] || s.state}</span>
          {#if s.after?.length && s.state === 'waiting'}
            <div class="muted small">après la sous-question {s.after.join(', ')}</div>
          {/if}
          {#if s.planned}
            <div class="muted small">prévue : {s.planned}</div>
          {/if}
          {#if s.queries?.length > 1}
            <div class="muted small">requêtes : {s.queries.join(' · ')}</div>
          {/if}
          {#if s.missing && s.state !== 'answered'}
            <div class="muted small">manque : {s.missing}</div>
          {/if}
        </li>
      {/each}
    </ol>
    {#if run.rounds.length}
      <p class="muted small">{run.rounds.length} tour{run.rounds.length > 1 ? 's' : ''} de recherche</p>
    {/if}
    {#if run.researchDone}
      <p class="muted small">
        {stoppedLabel[run.researchDone.stopped] || run.researchDone.stopped} · {run.researchDone.passages} passages pour la synthèse
      </p>
    {/if}
  </section>
{:else if run.running}
  <p class="muted">découpage de la question…</p>
{/if}
