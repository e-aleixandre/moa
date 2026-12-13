import { describe, expect, test } from 'bun:test';
import { daybreakBlocks, supportsDaybreak } from './daybreak-model.js';
import { deriveModelSpecs } from '../../data/selectors.js';
import { daybreakMigrationLine, projectStream } from '../../data/stream-model.js';

const models = deriveModelSpecs([
  { id: 'gpt-6-sol', name: 'GPT-6 Sol', provider: 'openai', daybreak_supported: true },
  { id: 'gpt-6.1-sol', name: 'GPT-6.1 Sol', provider: 'openai' },
  { id: 'claude-opus-4-8', name: 'Claude Opus 4.8', provider: 'anthropic' },
]);
const [sol, sol61, opus] = models;
const unknown = deriveModelSpecs([{ id: 'gpt-6-sol', name: 'GPT-6 Sol', provider: 'openai' }]);

describe('daybreak switch', () => {
  test('/api/models daybreak_supported reaches the spec', () => {
    expect(sol.daybreakSupported).toBe(true);
    expect(sol61.daybreakSupported).toBe(false);
  });

  test('only the selected OpenAI model can advertise the switch', () => {
    expect(supportsDaybreak(sol)).toBe(true);
    expect(supportsDaybreak(sol61)).toBe(false);
    expect(supportsDaybreak(undefined)).toBe(false);
    for (const provider of ['anthropic', 'xai', 'antigravity', 'opencode', 'google']) {
      expect(supportsDaybreak({ ...sol, provider })).toBe(false);
    }
  });

  test('a cold catalog neither advertises nor blocks', () => {
    expect(supportsDaybreak(unknown[0])).toBe(false);
    expect(daybreakBlocks(unknown[0], unknown, true)).toBe(false);
  });

  test('with Daybreak on, only incompatible OpenAI models are blocked', () => {
    expect(daybreakBlocks(sol61, models, true)).toBe(true);
    expect(daybreakBlocks(sol, models, true)).toBe(false);
    expect(daybreakBlocks(opus, models, true)).toBe(false);
    expect(daybreakBlocks(sol61, models, false)).toBe(false);
  });
});

describe('legacy Daybreak migration line', () => {
  const legacy = { role: 'assistant', requested_model: 'gpt-daybreak-blue-latest', model: 'gpt-5.6-sol', content: [{ type: 'text', text: 'one' }] };
  const migrated = { role: 'assistant', requested_model: 'gpt-6-sol', model: 'gpt-6-sol', access_program: 'daybreak_blue', content: [{ type: 'text', text: 'two' }] };

  test('marks the first response after the alias, once', () => {
    expect(daybreakMigrationLine('gpt-daybreak-blue-latest', migrated)).toBe('Daybreak now runs on GPT-6 Sol');
    expect(daybreakMigrationLine('gpt-6-sol', migrated)).toBe('');
    expect(daybreakMigrationLine('', migrated)).toBe('');
    expect(daybreakMigrationLine('gpt-daybreak-blue-latest', { ...migrated, access_program: undefined })).toBe('');
  });

  test('projects as one quiet system line between the two turns', () => {
    const blocks = projectStream({ messages: [
      { role: 'user', content: [{ type: 'text', text: 'hello' }] }, legacy,
      { role: 'user', content: [{ type: 'text', text: 'hello' }] }, migrated,
      { role: 'user', content: [{ type: 'text', text: 'hello' }] }, migrated,
    ] });
    const lines = blocks.filter((b) => b.kind === 'system' && b.text === 'Daybreak now runs on GPT-6 Sol');
    expect(lines.length).toBe(1);
  });
});
