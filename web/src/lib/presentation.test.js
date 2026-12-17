import test from 'node:test';
import assert from 'node:assert/strict';
import { summaryState, pagePassages, orderedResults, citedSources } from './presentation.js';

test('summary stays pending through source gathering and becomes ready only after answer.done', () => {
  assert.equal(summaryState({ status: 'running', budget: {} }).state, 'pending');
  assert.equal(summaryState({ status: 'running', answer: 'Début' }).state, 'writing');
  assert.equal(summaryState({ status: 'running', answer: 'Dakar', answerDone: {} }).state, 'ready');
  assert.equal(summaryState({ status: 'failed', answer: 'Dakar', answerDone: {} }).state, 'ready');
  assert.equal(summaryState({ status: 'done', answer: ' ', answerDone: {} }).state, 'unavailable');
});

test('final passage ranking reorders results and keeps unread results ahead of rejected pages', () => {
  const results = ['financial-capital', 'unread', 'capital-city', 'geography'].map((url) => ({ url }));
  const ranking = [
    { url: 'financial-capital', relevant: false },
    { url: 'capital-city' },
    { url: 'capital-city', relevant: false },
    { url: 'geography', relevant: true },
  ];
  assert.strictEqual(orderedResults(results, { ranking, final: false }), results);
  assert.deepEqual(orderedResults(results, { ranking, final: true }).map((r) => r.url),
    ['capital-city', 'geography', 'unread', 'financial-capital']);
});

test('answer sources only include cited passages, in order of citation', () => {
  const sourcesByN = { 1: { n: 1 }, 2: { n: 2 }, 3: { n: 3 } };
  assert.deepEqual(citedSources({ sourcesByN, cited: [3, 5, 2] }), [sourcesByN[3], sourcesByN[2]]);
});
test('no-answer, cancelled, failed and disconnected runs never show a false ready state', () => {
  for (const status of ['done', 'cancelled', 'failed', 'lost']) assert.notEqual(summaryState({ status, answer: 'Partiel' }).state, 'ready');
  assert.equal(summaryState({ status: 'done', none: {} }).state, 'unavailable');
});
test('page passages follow ranking without duplicates and retain unranked content', () => {
  const a = { url: 'a', index: 0, body: 'A' }, b = { url: 'a', index: 1, body: 'B' };
  assert.deepEqual(pagePassages({ ranked: [{ url: 'a', passage: b }], passages: { a, b, c: { url: 'c', index: 0 } } }, 'a'), [b, a]);
});
