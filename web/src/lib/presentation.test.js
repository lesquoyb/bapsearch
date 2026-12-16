import test from 'node:test';
import assert from 'node:assert/strict';
import { summaryState, pagePassages } from './presentation.js';

test('summary stays pending through source gathering and becomes ready only after answer.done', () => {
  assert.equal(summaryState({ status: 'running', budget: {} }).state, 'pending');
  assert.equal(summaryState({ status: 'running', answer: 'Début' }).state, 'writing');
  assert.equal(summaryState({ status: 'running', answerDone: {} }).state, 'ready');
  assert.equal(summaryState({ status: 'failed', answerDone: {} }).state, 'ready');
});
test('no-answer, cancelled, failed and disconnected runs never show a false ready state', () => {
  for (const status of ['done', 'cancelled', 'failed', 'lost']) assert.notEqual(summaryState({ status, answer: 'Partiel' }).state, 'ready');
  assert.equal(summaryState({ status: 'done', none: {} }).state, 'unavailable');
});
test('page passages follow ranking without duplicates and retain unranked content', () => {
  const a = { url: 'a', index: 0, body: 'A' }, b = { url: 'a', index: 1, body: 'B' };
  assert.deepEqual(pagePassages({ ranked: [{ url: 'a', passage: b }], passages: { a, b, c: { url: 'c', index: 0 } } }, 'a'), [b, a]);
});
