export function summaryState(run) {
  if (run.answerDone) return { label: 'Synthèse prête', state: 'ready' };
  if (run.none) return { label: 'Aucune synthèse disponible', state: 'unavailable' };
  if (run.status === 'failed') return { label: 'La synthèse a échoué', state: 'failed' };
  if (run.status === 'cancelled') return { label: 'Synthèse interrompue', state: 'unavailable' };
  if (run.status === 'lost') return { label: 'Connexion perdue', state: 'failed' };
  if (run.answer) return { label: 'Synthèse en cours de rédaction…', state: 'writing' };
  if (run.status === 'done') return { label: 'Aucune synthèse disponible', state: 'unavailable' };
  return { label: 'Synthèse en préparation…', state: 'pending' };
}

export function pagePassages(run, url) {
  const ranked = run.ranked.filter((p) => p.url === url && p.passage).map((p) => p.passage);
  const seen = new Set(ranked.map((p) => p.index));
  return [...ranked, ...Object.values(run.passages).filter((p) => p.url === url && !seen.has(p.index))];
}
