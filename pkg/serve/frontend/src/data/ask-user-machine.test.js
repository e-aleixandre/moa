// ask-user-machine.test.js — run with `bun test`
import { test, expect, describe } from 'bun:test';
import {
  initAnswers, setAnswer, firstUnanswered, allAnswered, skipAnswers, skipActivates, submitBlocked,
  appendDictation, initSelections, toggleSelection, composeMultiAnswer, finalAnswers,
  parseMultiAnswer,
} from './ask-user-machine.js';

const QUESTIONS = [
  { question: 'Online or offline?' },
  { question: 'Which region?' },
  { question: 'Notify who?' },
];

test('initAnswers seeds one empty string per question', () => {
  expect(initAnswers(QUESTIONS)).toEqual(['', '', '']);
  expect(initAnswers([])).toEqual([]);
});

test('setAnswer replaces only the targeted index, others untouched', () => {
  let answers = initAnswers(QUESTIONS);
  answers = setAnswer(answers, 1, 'eu-west');
  expect(answers).toEqual(['', 'eu-west', '']);
  const again = setAnswer(answers, 0, 'online');
  expect(again).toEqual(['online', 'eu-west', '']);
  // Original array from the previous step is untouched (pure).
  expect(answers).toEqual(['', 'eu-west', '']);
});

test('firstUnanswered finds the first blank/whitespace-only answer', () => {
  expect(firstUnanswered(['a', '', 'c'])).toBe(1);
  expect(firstUnanswered(['a', '   ', 'c'])).toBe(1);
  expect(firstUnanswered(['a', 'b', 'c'])).toBe(-1);
  expect(firstUnanswered(['', '', ''])).toBe(0);
});

test('allAnswered is true only when every answer is non-blank', () => {
  expect(allAnswered(['a', 'b', 'c'])).toBe(true);
  expect(allAnswered(['a', '', 'c'])).toBe(false);
  expect(allAnswered([])).toBe(true);
});

test('skipAnswers fills blanks with (skipped) but keeps existing answers', () => {
  const answers = ['online', '', '  '];
  expect(skipAnswers(QUESTIONS, answers)).toEqual(['online', '(skipped)', '(skipped)']);
});

test('skipAnswers on an all-blank set returns all sentinels', () => {
  expect(skipAnswers(QUESTIONS, initAnswers(QUESTIONS))).toEqual(['(skipped)', '(skipped)', '(skipped)']);
});

describe('skipActivates', () => {
  test('a click whose own pointerdown landed on Skip is the user', () => {
    expect(skipActivates({ armedPointerId: 3, pointerId: 3, detail: 1 })).toBe(true);
  });

  test('a click with no arming at all is inherited from another gesture', () => {
    expect(skipActivates({ armedPointerId: null, pointerId: 3, detail: 1 })).toBe(false);
  });

  test('a click cannot borrow an earlier gesture arming', () => {
    expect(skipActivates({ armedPointerId: 2, pointerId: 7, detail: 1 })).toBe(false);
  });

  test('an engine without pointerId still activates when armed', () => {
    expect(skipActivates({ armedPointerId: true, pointerId: undefined, detail: 1 })).toBe(true);
  });

  test('keyboard and assistive activations are honoured unarmed', () => {
    expect(skipActivates({ armedPointerId: null, detail: 0 })).toBe(true);
  });
});

describe('appendDictation', () => {
  test('fills an empty answer', () => {
    expect(appendDictation(['', ''], 0, 'hello there')).toEqual(['hello there', '']);
  });

  test('appends to existing text so an answer can be spoken in passes', () => {
    expect(appendDictation(['first part'], 0, 'second part'))
      .toEqual(['first part second part']);
  });

  test('does not double the separator when the text already ends in space', () => {
    expect(appendDictation(['first part '], 0, 'second')).toEqual(['first part second']);
    expect(appendDictation(['line\n'], 0, 'next')).toEqual(['line\nnext']);
  });

  test('speaking replaces a picked option — reaching for the mic means the words win', () => {
    const options = ['Yes', 'No'];
    expect(appendDictation(['Yes'], 0, 'actually it depends', options))
      .toEqual(['actually it depends']);
  });

  test('an answer equal to an option label is treated as a pick, as the card does', () => {
    // AskUserPrompt already blanks the free-text field when the answer matches
    // an option label (it is shown as a highlighted button instead), so
    // dictation must treat it the same way or the two would disagree.
    expect(appendDictation(['Yes'], 0, 'but only on Tuesdays', ['Yes', 'No']))
      .toEqual(['but only on Tuesdays']);
    // With no options in play there is nothing to have been picked.
    expect(appendDictation(['Yes'], 0, 'but only on Tuesdays'))
      .toEqual(['Yes but only on Tuesdays']);
  });

  test('an out-of-range index leaves the answers alone', () => {
    const answers = ['a', 'b'];
    expect(appendDictation(answers, 5, 'spoken')).toBe(answers);
    expect(appendDictation(answers, -1, 'spoken')).toBe(answers);
  });

  test('blank or whitespace-only speech changes nothing', () => {
    const answers = ['kept'];
    expect(appendDictation(answers, 0, '   ')).toBe(answers);
    expect(appendDictation(answers, 0, '')).toBe(answers);
    expect(appendDictation(answers, 0, null)).toBe(answers);
  });

  test('other answers are untouched', () => {
    expect(appendDictation(['a', 'b', 'c'], 1, 'spoken'))
      .toEqual(['a', 'b spoken', 'c']);
  });

  test('the transcript is trimmed before it is joined', () => {
    expect(appendDictation(['start'], 0, '  spoken  ')).toEqual(['start spoken']);
  });
});

describe('multiple-choice questions', () => {
  const MQ = [
    { question: 'Which?', options: ['A', 'B', 'C', 'D'], multiple: true },
    { question: 'One?', options: ['x', 'y'] },
  ];

  test('initSelections seeds an empty selection per question', () => {
    expect(initSelections(MQ)).toEqual([[], []]);
  });

  test('toggleSelection adds and removes one label, leaving other questions alone', () => {
    let sel = initSelections(MQ);
    sel = toggleSelection(sel, 0, 'C');
    sel = toggleSelection(sel, 0, 'A');
    expect(sel).toEqual([['C', 'A'], []]);
    sel = toggleSelection(sel, 0, 'C');
    expect(sel).toEqual([['A'], []]);
  });

  test('composeMultiAnswer lists the picks in option order, then the free text', () => {
    expect(composeMultiAnswer(['C', 'A'], ['A', 'B', 'C', 'D'], '  because  ')).toBe('A; C; because');
    expect(composeMultiAnswer(['B'], ['A', 'B'], '')).toBe('B');
    expect(composeMultiAnswer([], ['A', 'B'], 'only text')).toBe('only text');
    expect(composeMultiAnswer([], ['A', 'B'], '  ')).toBe('');
  });

  test('finalAnswers composes multiple questions and leaves the others as typed', () => {
    const answers = ['why', 'y'];
    const sel = [['D', 'B'], []];
    expect(finalAnswers(MQ, answers, sel)).toEqual(['B; D; why', 'y']);
  });

  test('skipAnswers on a multiple question keeps picks and skips only a truly blank one', () => {
    const fin = finalAnswers(MQ, ['', ''], [['A'], []]);
    expect(skipAnswers(MQ, fin)).toEqual(['A', '(skipped)']);
  });

  test('parseMultiAnswer splits the answer back into picks and free text', () => {
    expect(parseMultiAnswer('A; C; because', ['A', 'B', 'C', 'D'])).toEqual({ picked: ['A', 'C'], free: 'because' });
    expect(parseMultiAnswer('B', ['A', 'B'])).toEqual({ picked: ['B'], free: '' });
    expect(parseMultiAnswer('just words', ['A', 'B'])).toEqual({ picked: [], free: 'just words' });
    expect(parseMultiAnswer('a; b', ['a; b', 'c'])).toEqual({ picked: ['a; b'], free: '' });
    expect(parseMultiAnswer('(skipped)', ['A'])).toEqual({ picked: [], free: '(skipped)' });
  });

  test('an option that starts with another option is not read as that option plus text', () => {
    expect(parseMultiAnswer('a; b', ['a', 'a; b'])).toEqual({ picked: ['a; b'], free: '' });
    expect(parseMultiAnswer('a; a; b', ['a', 'a; b'])).toEqual({ picked: ['a', 'a; b'], free: '' });
    expect(parseMultiAnswer('a; b; why', ['a', 'a; b'])).toEqual({ picked: ['a; b'], free: 'why' });
  });

  test('free text containing the separator stays free text', () => {
    expect(parseMultiAnswer('a; see; later', ['a', 'b'])).toEqual({ picked: ['a'], free: 'see; later' });
    expect(parseMultiAnswer('x; y', ['a', 'b'])).toEqual({ picked: [], free: 'x; y' });
  });
});

test('submitBlocked: only a lone, blank, visible question has nothing to submit', () => {
  expect(submitBlocked({ last: true, canSubmit: false, count: 1 })).toBe(true);
  expect(submitBlocked({ last: true, canSubmit: true, count: 1 })).toBe(false);
  expect(submitBlocked({ last: true, canSubmit: false, count: 3 })).toBe(false);
  expect(submitBlocked({ last: false, canSubmit: false, count: 3 })).toBe(false);
});
