import { defaultLocale, translate } from './i18n.js';

const translateDefault = (key) => translate(defaultLocale, key);

export function summaryState(run, t = translateDefault) {
  if (run.answerDone) return { label: t('summaryReady'), state: 'ready' };
  if (run.none) return { label: t('summaryUnavailable'), state: 'unavailable' };
  if (run.status === 'failed') return { label: t('summaryFailed'), state: 'failed' };
  if (run.status === 'cancelled') return { label: t('summaryCancelled'), state: 'unavailable' };
  if (run.status === 'lost') return { label: t('connectionLost'), state: 'failed' };
  if (run.answer) return { label: t('summaryWriting'), state: 'writing' };
  if (run.status === 'done') return { label: t('summaryUnavailable'), state: 'unavailable' };
  return { label: t('summaryPending'), state: 'pending' };
}

export function pagePassages(run, url) {
  const ranked = run.ranked.filter((p) => p.url === url && p.passage).map((p) => p.passage);
  const seen = new Set(ranked.map((p) => p.index));
  return [...ranked, ...Object.values(run.passages).filter((p) => p.url === url && !seen.has(p.index))];
}
