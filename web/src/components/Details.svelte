<script>
  let { run, feedback, give } = $props();

  // The ranking can hold hundreds of passages: show them a page at a time.
  const page = 20;
  let shown = $state(page);

  const modeLabel = {
    relevant: 'passages jugés pertinents',
    unrejected: 'passages non rejetés',
    all: 'meilleurs passages',
  };
</script>

<details class="details">
  <summary>Détails</summary>

  {#if run.engines.length}
    <h4>Moteurs</h4>
    <ul class="plain small">
      {#each run.engines as e (e.engine)}
        <li>{e.engine} : {e.results} résultats en {(e.duration_ns / 1e9).toFixed(1)} s{e.error ? ` — ${e.error}` : ''}</li>
      {/each}
    </ul>
  {/if}

  {#if run.reformulation?.engines?.length}
    <h4>Moteurs, avec d’autres mots</h4>
    <ul class="plain small">
      {#each run.reformulation.engines as e (e.engine)}
        <li>{e.engine} : {e.results} résultats en {(e.duration_ns / 1e9).toFixed(1)} s{e.error ? ` — ${e.error}` : ''}</li>
      {/each}
    </ul>
  {/if}

  {#if run.pagesDone}
    <h4>Pages</h4>
    <p class="small">
      {run.pagesDone.read} téléchargées, {run.pagesDone.failed} inaccessibles, {run.pagesDone.readable} lisibles,
      {run.pagesDone.passages} passages{run.pagesDone.abandoned ? `, ${run.pagesDone.abandoned} abandonnées à l’échéance` : ''}.
    </p>
  {/if}

  {#if run.budget}
    {@const b = run.budget}
    <h4>Budget de la réponse</h4>
    <p class="small">
      {modeLabel[b.mode] || b.mode}{b.mode_reason ? ` (${b.mode_reason})` : ''} · contexte {b.context_tokens} tokens,
      prompt {b.prompt_tokens}{b.exact ? '' : ' (estimé)'}, réserve {b.reserve_tokens} · {b.sources.length} source{b.sources.length > 1 ? 's' : ''} sur {b.ranked} passages classés.
      {#if b.irrelevant}{b.irrelevant} jugés non pertinents.{/if}
      {#if b.unjudged}{b.unjudged} non jugés.{/if}
      {#if b.no_room}{b.no_room} faute de place.{/if}
      {#if b.no_time}{b.no_time} faute de temps (lecture à {Math.round(b.read_tokens_per_s)} tokens/s).{/if}
    </p>
  {/if}

  {#if run.rankErrors.length}
    <h4>Classement</h4>
    <ul class="plain small error">
      {#each run.rankErrors as e, i (i)}<li>{e.ranker} : {e.error}</li>{/each}
    </ul>
  {/if}

  {#if run.ranking}
    <h4>
      Passages classés ({run.ranking.ranking.length}{run.ranking.refined ? `, ${run.ranking.refined} affinés` : ''}{run.ranking.unrefined
        ? `, ${run.ranking.unrefined} sans le temps de l’être`
        : ''})
    </h4>
    <ol class="passages">
      {#each run.ranked.slice(0, shown) as p (`${p.index}@${p.url}`)}
        {@const key = `passage:${p.index}@${p.url}`}
        <li class:irrelevant={p.relevant === false}>
          <div class="small muted">
            {p.by} {p.score.toFixed(2)}{p.relevant === true ? ' · pertinent' : p.relevant === false ? ' · non pertinent' : ''} ·
            <a href={p.url} target="_blank" rel="noopener noreferrer">{p.passage?.title || p.url}</a>
            {#if p.passage?.section?.length} — {p.passage.section.join(' › ')}{/if}
          </div>
          {#if p.passage}<p class="passage-body">{p.passage.body}</p>{/if}
          <span class="thumbs small" role="group" aria-label="Ce passage est-il utile ?">
            <button type="button" class:on={feedback[key] === 1} onclick={() => give({ target: 'passage', url: p.url, index: p.index, value: 1 })}>utile</button>
            <button type="button" class:on={feedback[key] === -1} onclick={() => give({ target: 'passage', url: p.url, index: p.index, value: -1 })}>inutile</button>
          </span>
        </li>
      {/each}
    </ol>
    {#if run.ranked.length > shown}
      <button type="button" class="link" onclick={() => (shown += page)}>{Math.min(page, run.ranked.length - shown)} de plus</button>
    {/if}
  {/if}

  {#if run.reasoning}
    <h4>Réflexion du modèle</h4>
    <pre class="small">{run.reasoning}</pre>
  {/if}

  <p class="small muted">run {run.id} · {run.lastSeq} événements</p>
</details>
