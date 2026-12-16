// A run as the UI sees it: the events of GET /api/runs/{id}/events folded into
// reactive state. One EventSource per run, nothing else: the browser resumes
// a broken stream by itself (Last-Event-ID), the server replays a finished
// run from its journal, and no timer ever asks for news.

// Every event type a search run can carry. EventSource only delivers named
// events to listeners registered for their name.
export const eventTypes = [
  'run.started', 'run.done', 'run.failed', 'run.cancelled', 'run.concluding',
  'results.raw', 'results.done', 'search.reformulating', 'search.reformulated',
  'page.fetched', 'page.failed', 'page.extracted', 'page.unreadable',
  'passages.ready', 'passages.failed', 'pages.done',
  'passages.ranked', 'passages.scored', 'rank.failed',
  'budget', 'answer.none', 'answer.status', 'answer.reasoning',
  'answer.delta', 'answer.citation', 'answer.done',
  'coverage.checked', 'coverage.failed',
  // Advanced mode (bloc 6).
  'plan.subquestions', 'subquestion.updated', 'research.round', 'research.done',
];

const terminal = new Set(['run.done', 'run.failed', 'run.cancelled']);

export const passageKey = (url, index) => `${index}@${url}`;

// Why the simple mode searched with other words (engine/fallback.go).
export const reformulationReason = {
  no_relevant: 'Rien de pertinent avec la question telle quelle',
  no_passage: 'Aucune page lisible avec la question telle quelle',
  failed: 'Les moteurs n’ont rien rendu pour la question telle quelle',
};

// merged keeps first's results, then those of then not in first.
function merged(first, then) {
  const seen = new Set(first.map((r) => r.url));
  return [...first, ...then.filter((r) => !seen.has(r.url))];
}

export class Run {
  id;
  status = $state('connecting'); // connecting, running, done, failed, cancelled, lost
  kind = $state('');
  input = $state({});
  started = $state(null);
  ended = $state(null);
  error = $state('');
  lastSeq = $state(0);

  results = $state([]);
  engines = $state([]);
  resultsDone = $state(false);
  pages = $state({}); // url → {state, title, image, error, passages, published}
  pagesDone = $state(null);
  passages = $state({}); // passageKey → passage
  ranking = $state(null); // last passages.ranked
  // The fallback: {reason, done, queries, error, engines} once the
  // question as typed left nothing to answer from.
  reformulation = $state(null);
  #earlier = []; // results of the search before the fallback
  refined = $state(0); // passages scored by the refining ranker so far
  rankErrors = $state([]);

  budget = $state(null);
  none = $state(null);
  serverStatus = $state('');
  reasoning = $state('');
  answer = $state('');
  cited = $state([]);
  answerDone = $state(null);
  coverage = $state(null);
  coverageError = $state('');

  // Advanced mode.
  subquestions = $state([]);
  rounds = $state([]);
  researchDone = $state(null);
  concluding = $state(false); // the user asked to answer with what was found

  #source = null;

  constructor(id) {
    this.id = id;
  }

  // phase says in words what the run is doing now.
  get phase() {
    if (this.status === 'done') return 'terminé';
    if (this.status === 'failed') return 'échec';
    if (this.status === 'cancelled') return 'annulé';
    if (this.status === 'lost') return 'connexion perdue';
    if (this.status === 'connecting') return 'connexion…';
    if (this.concluding && this.gathering) return 'arrêt de la recherche…';
    if (this.subquestions.length && !this.researchDone) return 'recherche approfondie…';
    if (this.answerDone && this.input.answer && !this.coverage && !this.coverageError) return 'vérification de la réponse…';
    if (this.budget && !this.answerDone) return this.serverStatus || (this.answer ? 'rédaction…' : 'lecture des sources par le modèle…');
    if (this.reformulation && !this.reformulation.done) return 'écriture d’autres requêtes…';
    if (this.ranking?.final) return this.input.answer ? 'préparation de la réponse…' : 'classement terminé';
    if (this.pagesDone) return 'classement des passages…';
    if (this.resultsDone) {
      // Only the first read.sources results are read; a page shows up with
      // its first event.
      const read = Object.keys(this.pages).length;
      return read ? `lecture des pages (${read})…` : 'lecture des pages…';
    }
    return 'recherche…';
  }

  // gathering: the run is still searching, reading or ranking, which the
  // user can ask it to stop to answer with what it found.
  get gathering() {
    if (this.kind === 'research') return !this.researchDone;
    if (this.budget || this.none) return false; // the answer has started
    if (this.reformulation && !this.reformulation.done) return true;
    return !this.ranking?.final;
  }

  get running() {
    return this.status === 'running' || this.status === 'connecting';
  }

  // sourcesByN maps a citation number to its source, for the renderer.
  get sourcesByN() {
    const map = {};
    for (const s of this.budget?.sources || []) map[s.n] = s;
    return map;
  }

  // ranked lists the passages in the last ranking's order, with their text.
  get ranked() {
    if (!this.ranking) return [];
    return this.ranking.ranking.map((ref) => ({ ...ref, passage: this.passages[passageKey(ref.url, ref.index)] }));
  }

  open() {
    if (this.#source) return;
    const source = new EventSource(`/api/runs/${encodeURIComponent(this.id)}/events`);
    this.#source = source;
    const handle = (e) => {
      let ev;
      try {
        ev = JSON.parse(e.data);
      } catch {
        return;
      }
      if (ev.seq <= this.lastSeq) return; // never twice, whatever happens
      this.lastSeq = ev.seq;
      this.apply(ev);
      if (terminal.has(ev.type)) this.close();
    };
    for (const type of eventTypes) source.addEventListener(type, handle);
    source.onopen = () => {
      if (this.status === 'connecting' || this.status === 'lost') this.status = 'running';
    };
    source.onerror = () => {
      // CONNECTING: the browser is retrying by itself, with Last-Event-ID.
      // CLOSED: the server said there is nothing more (204) or no such run.
      if (source.readyState === EventSource.CLOSED) {
        this.#source = null;
        if (this.running) this.status = this.lastSeq ? 'lost' : 'failed';
        if (!this.lastSeq) this.error = 'run introuvable';
      } else if (this.running) {
        this.status = 'lost';
      }
    };
  }

  close() {
    this.#source?.close();
    this.#source = null;
  }

  apply(ev) {
    const d = ev.data || {};
    switch (ev.type) {
      case 'run.started':
        this.status = 'running';
        this.kind = d.kind || '';
        this.input = d.input || {};
        this.started = ev.at;
        break;
      case 'run.done':
        this.status = 'done';
        this.ended = ev.at;
        break;
      case 'run.failed':
        this.status = 'failed';
        this.error = d.error || 'échec';
        this.ended = ev.at;
        break;
      case 'run.cancelled':
        this.status = 'cancelled';
        this.ended = ev.at;
        break;
      case 'run.concluding':
        this.concluding = true;
        break;
      case 'results.raw':
        this.results = d.results || [];
        this.engines = [...this.engines.filter((e) => e.engine !== d.engine?.engine), d.engine];
        break;
      case 'results.done':
        // After the fallback, its results first: the earlier ones gave
        // nothing to answer from.
        this.results = merged(d.results || [], this.#earlier);
        if (this.reformulation?.done) this.reformulation.engines = d.engines || [];
        else this.engines = d.engines || [];
        this.resultsDone = true;
        break;
      case 'search.reformulating':
        this.reformulation = { reason: d.reason, done: false, queries: [], error: '', engines: [] };
        break;
      case 'search.reformulated':
        this.reformulation = { ...this.reformulation, done: true, queries: d.queries || [], error: d.error || '' };
        if (!d.error) {
          // A second search follows. What the first found stays shown
          // until the second's own events replace it.
          this.#earlier = this.results;
          this.resultsDone = false;
          this.pagesDone = null;
          if (this.ranking) this.ranking = { ...this.ranking, final: false };
        }
        break;
      case 'page.fetched':
        this.page(d.url).state = 'fetched';
        break;
      case 'page.failed':
        Object.assign(this.page(d.url), { state: 'failed', error: d.error });
        break;
      case 'page.extracted':
        Object.assign(this.page(d.url), { state: 'extracted', title: d.title, image: d.image, published: d.published });
        break;
      case 'page.unreadable':
        Object.assign(this.page(d.url), { state: 'unreadable', error: d.error });
        break;
      case 'passages.ready':
        Object.assign(this.page(d.url), { state: 'read', passages: d.passages?.length || 0 });
        for (const p of d.passages || []) this.passages[passageKey(p.url, p.index)] = p;
        break;
      case 'passages.failed':
        Object.assign(this.page(d.url), { state: 'unreadable', error: d.error });
        break;
      case 'pages.done':
        this.pagesDone = d;
        break;
      case 'passages.ranked':
        this.ranking = d;
        this.refined = d.refined || 0;
        break;
      case 'passages.scored':
        this.refined += d.scores?.length || 0;
        break;
      case 'rank.failed':
        this.rankErrors = [...this.rankErrors, d];
        break;
      case 'budget':
        this.budget = d;
        break;
      case 'answer.none':
        this.none = d;
        break;
      case 'answer.status':
        this.serverStatus = d.status === 'loading' ? 'le modèle se charge…' : d.status || '';
        break;
      case 'answer.reasoning':
        this.reasoning += d.text || '';
        break;
      case 'answer.delta':
        this.serverStatus = '';
        this.answer += d.text || '';
        break;
      case 'answer.citation':
        if (d.valid) this.cited = [...this.cited, d.n];
        break;
      case 'answer.done':
        this.answerDone = d;
        this.answer = d.text ?? this.answer;
        this.cited = d.cited || this.cited;
        break;
      case 'coverage.checked':
        this.coverage = d;
        break;
      case 'coverage.failed':
        this.coverageError = d.error || 'échec';
        break;
      case 'plan.subquestions':
        this.subquestions = (d.subquestions || []).map((s) => ({ ...s }));
        break;
      case 'subquestion.updated': {
        const i = this.subquestions.findIndex((s) => s.id === d.id);
        if (i >= 0) this.subquestions[i] = { ...this.subquestions[i], ...d };
        else this.subquestions = [...this.subquestions, d];
        break;
      }
      case 'research.round':
        this.rounds = [...this.rounds, d];
        break;
      case 'research.done':
        this.researchDone = d;
        break;
    }
  }

  page(url) {
    this.pages[url] ??= { state: 'fetching' };
    return this.pages[url];
  }

  // unanswered is true when the run says its question is not (fully)
  // answered: the place to offer the advanced mode.
  get unanswered() {
    if (this.none) return true;
    return this.coverage && this.coverage.answered !== 'yes';
  }
}

// API calls. Actions are POSTs; reads are plain GETs done once, on demand.
export async function startSearch(input) {
  const resp = await fetch('/api/search', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(input),
  });
  const body = await resp.json().catch(() => ({}));
  if (!resp.ok) throw new Error(body.error || `HTTP ${resp.status}`);
  return body.run_id;
}

export async function startResearch(input) {
  const resp = await fetch('/api/research', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(input),
  });
  const body = await resp.json().catch(() => ({}));
  if (!resp.ok) throw new Error(body.error || `HTTP ${resp.status}`);
  return body.run_id;
}

export async function cancelRun(id) {
  await fetch(`/api/runs/${encodeURIComponent(id)}/cancel`, { method: 'POST' });
}

// concludeRun asks a run to stop searching and answer with what it found.
export async function concludeRun(id) {
  await fetch(`/api/runs/${encodeURIComponent(id)}/conclude`, { method: 'POST' });
}

export async function listRuns(after) {
  const query = after ? `?after=${encodeURIComponent(after)}` : '';
  const resp = await fetch(`/api/runs${query}`);
  if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
  return resp.json();
}

export async function getFeedback(id) {
  const resp = await fetch(`/api/runs/${encodeURIComponent(id)}/feedback`);
  if (!resp.ok) return [];
  return resp.json();
}

// sendFeedback records feedback; keepalive lets it leave even when the click
// navigates away (a source opened in the same tab).
export async function sendFeedback(id, feedback) {
  const resp = await fetch(`/api/runs/${encodeURIComponent(id)}/feedback`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(feedback),
    keepalive: true,
  });
  if (!resp.ok) {
    const body = await resp.json().catch(() => ({}));
    throw new Error(body.error || `HTTP ${resp.status}`);
  }
}
