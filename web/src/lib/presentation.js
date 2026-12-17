import { defaultLocale, translate } from './i18n.js';

const translateDefault = (key) => translate(defaultLocale, key);

export function summaryState(run, t = translateDefault) {
  if (run.none) return { label: t('summaryUnavailable'), state: 'unavailable' };
  if (run.answerDone) return run.answer?.trim()
    ? { label: t('summaryReady'), state: 'ready' }
    : { label: t('summaryUnavailable'), state: 'unavailable' };
  if (run.status === 'failed') return { label: t('summaryFailed'), state: 'failed' };
  if (run.status === 'cancelled') return { label: t('summaryCancelled'), state: 'unavailable' };
  if (run.status === 'lost') return { label: t('connectionLost'), state: 'failed' };
  if (run.answer) return { label: t('summaryWriting'), state: 'writing' };
  if (run.status === 'done') return { label: t('summaryUnavailable'), state: 'unavailable' };
  return { label: t('summaryPending'), state: 'pending' };
}

// Rank a page by its best eligible passage. Pages without ranked passages
// keep the search engine order, ahead of pages judged wholly irrelevant.
export function orderedResults(results, ranking) {
  if (!ranking?.final) return results;
  const positions = new Map();
  for (const [index, passage] of ranking.ranking.entries()) {
    if (passage.relevant !== false && !positions.has(passage.url)) positions.set(passage.url, index);
  }
  const rejected = new Set(ranking.ranking.filter((p) => p.relevant === false).map((p) => p.url));
  const position = (r) => positions.get(r.url) ?? ranking.ranking.length + Number(rejected.has(r.url));
  return [...results].sort((a, b) => position(a) - position(b));
}

export function citedSources(run) {
  const byNumber = run.sourcesByN;
  return run.cited.map((number) => byNumber[number]).filter(Boolean);
}

export function pagePassages(run, url) {
  const ranked = run.ranked.filter((p) => p.url === url && p.passage).map((p) => p.passage);
  const seen = new Set(ranked.map((p) => p.index));
  return [...ranked, ...Object.values(run.passages).filter((p) => p.url === url && !seen.has(p.index))];
}
