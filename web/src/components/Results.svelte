<script>
  let { run, feedback, give, opened } = $props();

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
      <li>
        <div class="result-head">
          <a href={r.url} target="_blank" rel="noopener noreferrer" onclick={() => opened(r.url)}>{r.title || r.url}</a>
          {#if page}
            <span class="page-state {page.state}" title={page.error || ''}>{pageLabel[page.state] || page.state}</span>
          {/if}
        </div>
        <div class="muted small">
          {host(r.url)} · {r.engines.join(', ')}{#if r.published} · {new Date(r.published).toLocaleDateString()}{/if}
        </div>
        {#if r.snippet}<p class="snippet">{r.snippet}</p>{/if}
        <span class="thumbs small" role="group" aria-label="Ce résultat est-il utile ?">
          <button type="button" class:on={feedback[`source:${r.url}`] === 1} onclick={() => give({ target: 'source', url: r.url, value: 1 })}>utile</button>
          <button type="button" class:on={feedback[`source:${r.url}`] === -1} onclick={() => give({ target: 'source', url: r.url, value: -1 })}>inutile</button>
        </span>
      </li>
    {/each}
  </ol>
{:else if run.resultsDone}
  <p class="muted">Aucun résultat.</p>
{/if}
