<script>
  import { render, escapeHTML } from '../lib/markdown.js';

  let { run, feedback, give, opened, onselect, prefix = 'answer' } = $props();

  const html = $derived(render(run.answer, run.sourcesByN).replace(/href="#source-(\d+)"/g, (_, n) => `href="#${escapeHTML(prefix)}-source-${n}"`));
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

  const coverageLabel = { yes: 'répond à la question', partly: 'réponse partielle', no: 'ne répond pas' };
</script>

<article class="answer">
  {#if run.none}
    <p class="none">
      Pas de réponse : {run.none.reason === 'no passage was read' ? 'aucune page n’a pu être lue' : 'aucun passage lu n’a été jugé pertinent'}.
    </p>
    {#if run.none.best}
      <p class="muted">
        Le plus proche : <a href={run.none.best.url} target="_blank" rel="noopener noreferrer" onclick={() => opened(run.none.best.url)}
          >{run.none.best.title || host(run.none.best.url)}</a
        >
      </p>
    {/if}
  {:else if run.answer}
    <!-- render() escapes all text and writes only its own tags. -->
    <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
    <div class="markdown" {onclick}>{@html html}</div>
  {:else if run.reasoning && run.running}
    <p class="muted">le modèle réfléchit…</p>
  {:else if run.budget && run.running}
    <p class="muted">
      {run.serverStatus || 'le modèle lit les sources…'}
      {#if run.budget.read_tokens_per_s && run.budget.read_tokens}
        (environ {Math.max(1, Math.round(run.budget.read_tokens / run.budget.read_tokens_per_s))} s)
      {/if}
    </p>
  {:else if run.running}
    <p class="muted">la réponse viendra une fois les pages lues et classées</p>
  {/if}

  {#if run.answerDone || run.coverage}
    <footer class="answer-meta">
      {#if run.coverage}
        <span class="coverage {run.coverage.answered}">{coverageLabel[run.coverage.answered]}</span>
      {:else if run.coverageError}
        <span class="muted" title={run.coverageError}>vérification impossible</span>
      {/if}
      {#if run.answerDone?.invalid?.length}
        <span class="error">citations sans source : {run.answerDone.invalid.join(', ')}</span>
      {/if}
      {#if run.answerDone}
        <span class="muted">
          premier mot {(run.answerDone.first_token_ms / 1000).toFixed(1)} s · réponse {(run.answerDone.duration_ms / 1000).toFixed(1)} s
        </span>
        <span class="thumbs" role="group" aria-label="Avis sur la réponse">
          <button type="button" class:on={feedback.answer === 1} aria-pressed={feedback.answer === 1} onclick={() => give({ target: 'answer', value: 1 })} title="Bonne réponse">Utile</button>
          <button type="button" class:on={feedback.answer === -1} aria-pressed={feedback.answer === -1} onclick={() => give({ target: 'answer', value: -1 })} title="Mauvaise réponse">Inutile</button>
        </span>
      {/if}
    </footer>
  {/if}

  {#if run.budget?.sources?.length}
    <details class="answer-sources"><summary>Sources de la synthèse ({run.budget.sources.length})</summary><ol class="sources">
      {#each run.budget.sources as s (s.n)}
        <li id="{prefix}-source-{s.n}" class:cited={cited.has(s.n)} class:highlighted={highlighted === s.n}>
          <span class="n">{s.n}</span>
          <div>
            <a href={s.url} target="_blank" rel="noopener noreferrer" onclick={() => opened(s.url)}>{s.title || host(s.url)}</a>
            {#if s.section?.length}<span class="muted"> — {s.section.join(' › ')}</span>{/if}
            <div class="muted small">{host(s.url)} · {s.by} {s.score.toFixed(2)}{s.relevant === false ? ' · jugé non pertinent' : ''}</div>
          </div>
          <!-- Each [n] is one passage: the label goes to (question, passage). -->
          <span class="thumbs small" role="group" aria-label="Ce passage est-il utile ?">
            <button type="button" class:on={feedback[`passage:${s.index}@${s.url}`] === 1} onclick={() => give({ target: 'passage', url: s.url, index: s.index, value: 1 })} title="Passage utile">utile</button>
            <button type="button" class:on={feedback[`passage:${s.index}@${s.url}`] === -1} onclick={() => give({ target: 'passage', url: s.url, index: s.index, value: -1 })} title="Passage inutile">inutile</button>
          </span>
        </li>
      {/each}
    </ol></details>
  {/if}
</article>
