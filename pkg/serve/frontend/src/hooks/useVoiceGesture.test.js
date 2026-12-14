import { expect, test } from 'bun:test';

// Other suites mock hooks process-wide. Exercise the real Preact effects and
// controller together, replacing only the browser's recorder and transport.
for (const scenario of [
  'opening: denied', 'opening: cancel', 'opening: confirm', 'opening: switch', 'opening: unmount',
  'switch while recording', 'switch while transcribing', 'external stop', 'external stop without audio',
]) {
  test(`dictation: ${scenario}`, () => {
    const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/useVoiceGesture.mount.js`, scenario]);
    expect(result.exitCode, result.stderr.toString()).toBe(0);
  });
}

for (const scenario of ['send now', 'switch', 'unmount', 'external stop']) {
  test(`live preview: ${scenario}`, () => {
    const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/useVoiceGesture.preview.mount.js`, scenario]);
    expect(result.exitCode, result.stderr.toString()).toBe(0);
  });
}
