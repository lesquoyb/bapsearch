<script>
  import { tick } from 'svelte';
  import { pagePassages } from '../lib/presentation.js';
  let { run, feedback, give, opened, selected, onselect } = $props();

  let expanded = $state({});
  const passageNodes = new Map();
  const disclosureNodes = new Map();
  function register(node, { map, key }) {
    map.set(key, node);
    return { destroy() { map.delete(key); } };
  }
  export async function reveal(p) {
    const disclosure = disclosureNodes.get(p.url);
    if (!disclosure) return;
    expanded[p.url] = true;
    disclosure.open = true;
    await tick();
    const node = passageNodes.get(`${p.index}@${p.url}`) || disclosure;
    node.scrollIntoView({ block: 'start', behavior: 'instant' });
    node.focus({ preventScroll: true });
  }

  const pageLabel = {
    fetching: 'lecture…',
    fetched: 'téléchargée',
    extracted: 'extraite',
    read: 'lue',
    failed: 'inaccessible',
    unreadable: 'illisible',
  };

  function host(url) {
    try {
      return new URL(url).hostname.replace(/^www\./, '');
    } catch {
      return url;
    }
  }

  // The pictures go through bapsearch: the browser contacts no other site.
  function relayed(image) {
    return '/api/image?url=' + encodeURIComponent(image);
  }

  // Images of the pages read (og:image) and of the results, once each: a
  // carousel that costs no model.
  const images = $derived.by(() => {
    const seen = new Set();
    const list = [];
    for (const r of run.results) {
      const image = run.pages[r.url]?.image || r.image;
      if (image && /^https?:\/\//.test(image) && !seen.has(image)) {
        seen.add(image);
        list.push({ image, url: r.url, title: run.pages[r.url]?.title || r.title });
      }
    }
    return list;
  });
</script>

{#if images.length}
  <div class="carousel" aria-label="Images des sources">
    {#each images as im (im.image)}
      <a href={im.url} target="_blank" rel="noopener noreferrer" title={im.title} onclick={() => opened(im.url)}>
        <img src={relayed(im.image)} alt={im.title} loading="lazy" onerror={(e) => (e.currentTarget.parentElement.hidden = true)} />
      </a>
    {/each}
  </div>
{/if}

{#if run.results.length}
  <ol class="results">
    {#each run.results as r (r.url)}
      {@const page = run.pages[r.url]}
      {@const passages = pagePassages(run, r.url)}
      {@const source = run.budget?.sources?.find((s) => s.url === r.url)}
      <li class:active={selected?.url === r.url}>
        <button class="result-reference" type="button" disabled={!passages.length} aria-label={source ? `Afficher la source ${source.n}` : 'Afficher un passage de cette page'} onclick={() => onselect(source || passages[0])}>{source?.n || '—'}</button>
        <div class="result-content">
          <div class="source-meta"><span>{host(r.url)}</span>{#if page}<span class="page-state {page.state}" title={page.error || ''}>{pageLabel[page.state] || page.state}</span>{/if}</div>
          <h2><a href={r.url} target="_blank" rel="noopener noreferrer" onclick={() => opened(r.url)}>{r.title || r.url}</a></h2>
          {#if r.snippet}<p class="snippet">{r.snippet}</p>{/if}
          {#if passages.length}<details use:register={{ map: disclosureNodes, key: r.url }} class="inline-passages" tabindex="-1" ontoggle={(e) => (expanded[r.url] = e.currentTarget.open)}><summary>Lire les passages ({passages.length})</summary>{#if expanded[r.url]}{#each passages as p (p.index)}<div use:register={{ map: passageNodes, key: `${p.index}@${p.url}` }} class="inline-passage" class:chosen={selected?.url === p.url && selected?.index === p.index} tabindex="-1"><p>{p.body}</p><button class="link" type="button" onclick={() => onselect(p)}>Examiner ce passage</button></div>{/each}{/if}</details>{/if}
          <details class="result-feedback"><summary>Avis et provenance</summary><div class="result-actions"><span class="thumbs small" role="group" aria-label="Ce résultat est-il utile ?"><button type="button" class:on={feedback[`source:${r.url}`] === 1} aria-pressed={feedback[`source:${r.url}`] === 1} onclick={() => give({ target: 'source', url: r.url, value: 1 })}>Utile</button><button type="button" class:on={feedback[`source:${r.url}`] === -1} aria-pressed={feedback[`source:${r.url}`] === -1} onclick={() => give({ target: 'source', url: r.url, value: -1 })}>Inutile</button></span><span class="result-engines">{r.engines?.join(', ')}{#if r.published} · {new Date(r.published).toLocaleDateString()}{/if}</span></div></details>
        </div>
      </li>
    {/each}
  </ol>
{:else if run.resultsDone}<p class="empty">Aucun résultat. Essayez une autre formulation.</p>
{:else}<p class="empty" role="status">Recherche des premières sources…</p>{/if}
