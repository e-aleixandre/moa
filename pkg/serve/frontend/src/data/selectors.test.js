// selectors.test.js — run with `bun test`
import { test, expect } from 'bun:test';
import { clampThinkingLevel, deriveModelSpecs, matchSelectedModel, modelAccent, nextThinkingLevel, thinkingLevelsFor, thinkingOptionsFor, thinkingPositionFor } from './selectors.js';

test('deriveModelSpecs: known codename splits into codename + version/context subline', () => {
  const specs = deriveModelSpecs([
    { id: 'claude-opus-4-8', name: 'Claude Opus 4.8', provider: 'anthropic', max_input: 1_000_000 },
    { id: 'gpt-5.6-sol', name: 'GPT-5.6 Sol', provider: 'openai', max_input: 1_050_000 },
  ]);
  expect(specs[0]).toMatchObject({
    id: 'anthropic/claude-opus-4-8',
    catalogId: 'claude-opus-4-8',
    provider: 'anthropic',
    codename: 'Opus',
    sub: '4.8 · 1M ctx',
  });
  expect(specs[1]).toMatchObject({
    id: 'openai/gpt-5.6-sol',
    provider: 'openai',
    codename: 'Sol',
    sub: 'GPT-5.6 · 1M ctx',
  });
});

test('deriveModelSpecs: no known codename falls back to the full display name', () => {
  const specs = deriveModelSpecs([
    { id: 'gpt-5.5', name: 'GPT-5.5', provider: 'openai', max_input: 1_050_000 },
  ]);
  expect(specs[0].codename).toBe('GPT-5.5');
  expect(specs[0].sub).toBe('1M ctx');
});

test('deriveModelSpecs: missing max_input drops the context segment (no bogus "0 ctx")', () => {
  const specs = deriveModelSpecs([
    { id: 'custom-model', name: 'Custom Model', provider: 'openai' },
  ]);
  expect(specs[0].sub).not.toContain('ctx');
});

test('deriveModelSpecs: keeps the backend alias (empty string when absent) for the filter', () => {
  const specs = deriveModelSpecs([
    { id: 'gpt-5.6-sol', name: 'GPT-5.6 Sol', provider: 'openai', alias: 'sol', max_input: 1_050_000 },
    { id: 'custom-model', name: 'Custom Model', provider: 'openai' },
  ]);
  expect(specs[0].alias).toBe('sol');
  expect(specs[1].alias).toBe('');
});

test('matchSelectedModel: matches by exact or short display name', () => {
  const specs = deriveModelSpecs([
    { id: 'gpt-5.6-sol', name: 'GPT-5.6 Sol', provider: 'openai', max_input: 1_050_000 },
  ]);
  expect(matchSelectedModel(specs, 'GPT-5.6 Sol')).toBe('openai/gpt-5.6-sol');
  expect(matchSelectedModel(specs, undefined)).toBeUndefined();
});

test('modelAccent: known codenames get their mapped accent, unknown falls back to lavender', () => {
  expect(modelAccent('GPT-5.6 Sol')).toBe('lavender');
  expect(modelAccent('Claude Fable 5')).toBe('peach');
  expect(modelAccent('GPT-5.6 Terra')).toBe('teal');
  expect(modelAccent('Claude Haiku 4.5')).toBe('overlay1');
  expect(modelAccent('GPT-5.5')).toBe('lavender');
});

test('nextThinkingLevel: cycles off→low→medium→high→xhigh→off', () => {
  expect(nextThinkingLevel('off')).toBe('low');
  expect(nextThinkingLevel('low')).toBe('medium');
  expect(nextThinkingLevel('medium')).toBe('high');
  expect(nextThinkingLevel('high')).toBe('xhigh');
  expect(nextThinkingLevel('xhigh')).toBe('off');
});

test('nextThinkingLevel: unknown level starts the cycle at "low"', () => {
  expect(nextThinkingLevel('none')).toBe('low');
  expect(nextThinkingLevel(undefined)).toBe('low');
});


test('nextThinkingLevel: Grok cycles only supported persisted levels', () => {
  expect(nextThinkingLevel('low', ['low', 'medium', 'high'])).toBe('medium');
  expect(nextThinkingLevel('high', ['low', 'medium', 'high'])).toBe('low');
});

test('thinkingLevelsFor: each Anthropic model offers only the levels it accepts', () => {
  const alwaysOn = ['low', 'medium', 'high', 'xhigh'];
  const cases = {
    'claude-fable-5-2': alwaysOn,
    'claude-fable-5-1': alwaysOn,
    'claude-fable-5': alwaysOn,
    'claude-opus-5-6': alwaysOn,
    'claude-opus-5-5': alwaysOn,
    'claude-opus-5': undefined,
    'claude-opus-4-8': undefined,
    'claude-sonnet-5-6': alwaysOn,
    'claude-sonnet-5-5': undefined,
    'claude-sonnet-5': undefined,
    'claude-haiku-4-5-20251001': ['off', 'low', 'medium', 'high'],
  };
  for (const [catalogId, levels] of Object.entries(cases)) {
    expect(thinkingLevelsFor({ catalogId, provider: 'anthropic' })).toEqual(levels);
  }
  expect(thinkingLevelsFor({ catalogId: 'grok-4.6', provider: 'xai' })).toEqual(['low', 'medium', 'high']);
  expect(thinkingLevelsFor({ catalogId: 'muse-spark-1.3', provider: 'meta' })).toEqual([
    'low', 'medium', 'high', 'xhigh',
  ]);
});

test('clampThinkingLevel: off on an always-on model becomes high', () => {
  expect(clampThinkingLevel('off', ['low', 'medium', 'high', 'xhigh'])).toBe('high');
  expect(clampThinkingLevel('medium', ['low', 'medium', 'high', 'xhigh'])).toBe('medium');
  expect(clampThinkingLevel('off', undefined)).toBe('off');
});

test('thinkingOptionsFor: Astra labels the five persisted positions with backend efforts', () => {
  const astra = {
    catalogId: 'gpt-6-astra', provider: 'openai',
    reasoningEfforts: ['low', 'medium', 'high', 'xhigh', 'max'],
  };
  expect(thinkingOptionsFor(astra).map(({ value, label }) => [value, label])).toEqual([
    ['off', 'low'], ['low', 'medium'], ['medium', 'high'], ['high', 'xhigh'], ['xhigh', 'max'],
  ]);
  for (const [position, effort] of [['off', 'low'], ['low', 'medium'], ['medium', 'high'], ['high', 'xhigh'], ['xhigh', 'max']]) {
    expect(thinkingPositionFor(effort, astra)).toBe(position);
  }
  expect(thinkingOptionsFor(astra).find((option) => option.label === 'max')).toMatchObject({ value: 'xhigh', bars: 4 });
});

test('thinkingOptionsFor: models without backend efforts retain the standard labels', () => {
  const terra = { catalogId: 'gpt-5.6-terra', provider: 'openai' };
  expect(thinkingOptionsFor(terra).map(({ value, label }) => [value, label])).toEqual([
    ['off', 'off'], ['low', 'low'], ['medium', 'medium'], ['high', 'high'], ['xhigh', 'xhigh'],
  ]);
  expect(thinkingPositionFor('xhigh', terra)).toBe('xhigh');
  expect(thinkingPositionFor('low', terra)).toBe('low');
  expect(thinkingPositionFor('medium', terra)).toBe('medium');
  expect(thinkingPositionFor('high', terra)).toBe('high');
  expect(thinkingOptionsFor(terra).find((option) => option.label === 'xhigh')).toMatchObject({ value: 'xhigh', bars: 4 });
});

test('thinkingOptionsFor: each Antigravity model shows its own levels, from low', () => {
  const [neon, carbon, orchestrator] = deriveModelSpecs([
    { id: 'agy.neon', name: 'Gemini 4 Neon (Antigravity)', provider: 'antigravity', reasoning_efforts: ['Low', 'Medium', 'High', 'Extra'] },
    { id: 'agy.carbon', name: 'Gemini 4 Carbon (Antigravity)', provider: 'antigravity', reasoning_efforts: ['Low', 'Medium', 'High'] },
    { id: 'agy.orchestrator', name: 'Orchestrator (Antigravity)', provider: 'antigravity', no_thinking: true },
  ]);
  expect(thinkingOptionsFor(neon).map(({ value, label }) => [value, label])).toEqual([
    ['low', 'Low'], ['medium', 'Medium'], ['high', 'High'], ['xhigh', 'Extra'],
  ]);
  expect(thinkingOptionsFor(carbon).map(({ value, label }) => [value, label])).toEqual([
    ['low', 'Low'], ['medium', 'Medium'], ['high', 'High'],
  ]);
  expect(thinkingPositionFor('xhigh', carbon)).toBe('high');
  // off is not an agy level: the backend sends the model's first level, and
  // the selector shows that one.
  expect(thinkingPositionFor('off', neon)).toBe('low');
  expect(thinkingPositionFor('off', carbon)).toBe('low');
  expect(thinkingOptionsFor(orchestrator)).toEqual([]);
});

test('thinkingOptionsFor: a configured ACP agent shows its models\' own levels too', () => {
  const [hydrogen, plain] = deriveModelSpecs([
    { id: 'myagent/vendor/hydrogen', name: 'Hydrogen (My Agent)', provider: 'myagent', agent: true, reasoning_efforts: ['Low', 'Medium', 'High', 'Xhigh', 'Default'] },
    { id: 'myagent/vendor/plain', name: 'Plain (My Agent)', provider: 'myagent', agent: true, no_thinking: true },
  ]);
  expect(thinkingOptionsFor(hydrogen).map(({ value, label }) => [value, label])).toEqual([
    ['low', 'Low'], ['medium', 'Medium'], ['high', 'High'], ['xhigh', 'Xhigh'],
  ]);
  expect(thinkingPositionFor('off', hydrogen)).toBe('low');
  expect(thinkingOptionsFor(plain)).toEqual([]);
});

test('deriveModelSpecs: Antigravity models strip redundant provider/family text from codename and sub', () => {
  const specs = deriveModelSpecs([
    { id: 'agy.gemini-4-neon', name: 'Gemini 4 Neon (Antigravity)', provider: 'antigravity', max_input: 1_000_000 },
    { id: 'agy.gemini-4-carbon', name: 'Gemini 4 Carbon (Antigravity)', provider: 'antigravity' },
    { id: 'agy.gemini-4-hydrogen', name: 'Gemini 4 Hydrogen (Antigravity)', provider: 'antigravity' },
    { id: 'agy.gemini-pro-orchestrator-neon', name: 'Orchestrator (Neon) (Antigravity)', provider: 'antigravity' },
    { id: 'agy.gemini-pro-orchestrator-carbon', name: 'Orchestrator (Carbon) (Antigravity)', provider: 'antigravity' },
    { id: 'agy.gemini-pro-orchestrator-argon', name: 'Orchestrator (Argon) (Antigravity)', provider: 'antigravity' },
    { id: 'agy.gemini-pro-orchestrator', name: 'Orchestrator (Antigravity)', provider: 'antigravity' },
    { id: 'antigravity', name: 'Gemini (Antigravity default)', provider: 'antigravity' },
    { id: 'agy.claude-opus-5-5', name: 'Claude Opus 5.5 (Antigravity)', provider: 'antigravity' },
  ]);
  expect(specs.map(({ codename, sub }) => ({ codename, sub }))).toEqual([
    { codename: 'Neon', sub: '4 · 1M ctx' },
    { codename: 'Carbon', sub: '4' },
    { codename: 'Hydrogen', sub: '4' },
    { codename: 'Neon · Orch', sub: '' },
    { codename: 'Carbon · Orch', sub: '' },
    { codename: 'Argon · Orch', sub: '' },
    { codename: 'Orch', sub: '' },
    { codename: 'Gemini', sub: 'default' },
    { codename: 'Opus', sub: '5.5 · Antigravity' },
  ]);
});
