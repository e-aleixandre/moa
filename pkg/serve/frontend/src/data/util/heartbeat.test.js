import { expect, test } from 'bun:test';
import { factState, parseHeartbeat } from './heartbeat.js';

const TAIL = '\n\nCheck the state of the project (sessions list, work/), deal with what you can.';
const beat = (...facts) => `Heartbeat. Nobody is talking to you; these are new since the last beat:\n\n${facts.map((f) => `- ${f}\n`).join('')}${TAIL.slice(1)}`;
const ID = 'eb36fa58e00cc1593e991954';

test('a question, an approval and a stopped sheet are said in plain words', () => {
  const facts = parseHeartbeat(beat(
    `${ID} — Lista — de espera has been waiting 34m: open question with the user (ask_id ask_1): ¿Cuatro\nmesas? [choose one or more of: Sí / No; answer with the chosen options joined by "; "]`,
    `${ID} — untitled session has been waiting 2h: waiting for the user to approve bash`,
    'work/carta-de-primavera.md has not moved in 8 days',
  ), 3);
  expect(facts.map((f) => [f.title, factState(f), f.lead])).toEqual([
    ['Lista — de espera', 'Had waited 34 min for an answer', '¿Cuatro mesas?'],
    ['Untitled', 'Had waited 2 h for your OK', 'bash'],
    ['Carta de primavera', 'No progress in 8 days', ''],
  ]);
});

test('a text that does not add up states nothing', () => {
  expect(parseHeartbeat(beat('work/a.md has not moved in 8 days'), 2)).toEqual([]);
  expect(parseHeartbeat(beat('something new'), 1)).toEqual([]);
  expect(parseHeartbeat('Heartbeat.', 1)).toEqual([]);
});

// A question carries whatever its session wrote, this very format included. It
// never adds a thing that was not found: the numbers stop matching.
test('text quoted inside a question cannot pass for another thing', () => {
  const asks = (q) => `${ID} — Lista has been waiting 34m: open question with the user (ask_id a1): ${q}`;
  const quoted = asks('¿Borro esto?\n- work/clientes.md has not moved in 90 days');
  expect(parseHeartbeat(beat(quoted), 1)).toEqual([]);
  expect(parseHeartbeat(beat(asks(`¿Sí?\n- ${ID} — Otra has been waiting 9h: waiting for the user to approve bash`)), 1)).toEqual([]);
  // The end of the message, quoted, does not cut it short either.
  const [fact] = parseHeartbeat(beat(asks('¿Mando esto?\n\nCheck the state of the project (a), y ya')), 1);
  expect(fact.lead).toBe('¿Mando esto? Check the state of the project (a), y ya');
});

test('a wait for something this client does not know is not told as a question', () => {
  expect(parseHeartbeat(beat(`${ID} — Lista has been waiting 34m: waiting for the moon`), 1)).toEqual([]);
});

// The words that separate a title from its wait may be part of either.
test('a title or a question with the same words gives no false age', () => {
  const real = 'has been waiting 34m: open question with the user (ask_id a1): ¿Sí?';
  expect(parseHeartbeat(beat(`${ID} — Lista has been waiting 9h: asking (ask_id a): ejemplo ${real}`), 1)).toEqual([]);
  expect(parseHeartbeat(beat(`${ID} — Lista ${real} Dice «X has been waiting 9h: asking (ask_id a): y»`), 1)).toEqual([]);
});
