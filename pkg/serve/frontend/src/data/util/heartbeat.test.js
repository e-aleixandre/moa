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
