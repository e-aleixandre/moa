// ArtifactContent.image.test.jsx — mounts ArtifactContent with real Preact
// hooks on the shared mini-dom to verify that images mount directly with
// ?preview=1&v= without a sequential HEAD on the happy path, and that HEAD
// only runs on <img> onError to recover 404/410 status messages.

import { afterEach, beforeEach, expect, mock, test } from 'bun:test';
import { h, render } from 'preact';
import { act } from 'preact/test-utils';
import { installMiniDom } from '../../testing/mini-dom.js';
import { artifactFailure } from '../../data/artifacts-model.js';

// Other test files mock preact/hooks process-wide; restore the real hooks
// and import ArtifactContent fresh against them (same pattern as Requests.render.test.jsx).
const realHooks = { ...(await import('../../../node_modules/preact/hooks/dist/hooks.module.js')) };
mock.module('preact/hooks', () => realHooks);
const { ArtifactContent } = await import('./ArtifactContent.jsx?real-hooks');

const flush = () => new Promise((r) => setTimeout(r, 0));

function findTag(node, tag) {
  if (!node) return null;
  if (node.localName === tag || node.tagName?.toLowerCase() === tag) return node;
  for (const child of node.childNodes || []) {
    const hit = findTag(child, tag);
    if (hit) return hit;
  }
  return null;
}

let restoreDom;
let savedFetch;
let root;

beforeEach(() => {
  savedFetch = Object.getOwnPropertyDescriptor(globalThis, 'fetch');
  restoreDom = installMiniDom();
  root = document.createElement('div');
});

afterEach(() => {
  act(() => render(null, root));
  restoreDom();
  if (savedFetch) Object.defineProperty(globalThis, 'fetch', savedFetch);
  else delete globalThis.fetch;
});

test('mounts <img> directly with preview=1&v= without a prior HEAD request', () => {
  const calls = [];
  globalThis.fetch = async (url, init) => {
    calls.push({ url, init });
    return new Response(null, { status: 200 });
  };

  const artifact = {
    id: 'a1',
    name: 'photo.png',
    mime: 'image/png',
    url: '/api/sessions/s1/files/a1',
    updatedAt: '2026-12-06T12:00:00Z',
  };

  act(() => render(h(ArtifactContent, { artifact }), root));

  expect(calls.length).toBe(0);
  const img = findTag(root, 'img');
  expect(img).not.toBeNull();
  expect(img.src || img.getAttribute('src')).toBe('/api/sessions/s1/files/a1?preview=1&v=2026-12-06T12%3A00%3A00Z.0');
});

test('fires HEAD probe on <img> onError to recover 410 unavailable and 404 missing', async () => {
  for (const [status, kind] of [
    [410, 'unavailable'],
    [404, 'missing'],
  ]) {
    const calls = [];
    globalThis.fetch = async (url, init) => {
      calls.push({ url, init });
      return new Response(null, { status });
    };

    const artifact = {
      id: `a-${status}`,
      name: 'photo.png',
      mime: 'image/png',
      url: `/api/sessions/s1/files/a-${status}`,
      updatedAt: 't1',
    };

    act(() => render(h(ArtifactContent, { artifact }), root));

    expect(calls.length).toBe(0);
    const img = findTag(root, 'img');
    expect(img).not.toBeNull();

    await act(async () => {
      img.dispatch('error');
      await flush();
    });

    expect(calls.length).toBe(1);
    expect(calls[0].url).toBe(artifact.url);
    expect(calls[0].init).toMatchObject({ method: 'HEAD', cache: 'no-store' });
    expect(findTag(root, 'img')).toBeNull();
    expect(root.textContent).toContain('Not shown');
    expect(root.textContent).toContain(artifactFailure(kind).message);

    act(() => render(null, root));
  }
});

test('Retry increments attempt and remounts <img> with a new version parameter', async () => {
  globalThis.fetch = async () => new Response(null, { status: 500 });

  const artifact = {
    id: 'a-retry',
    name: 'photo.png',
    mime: 'image/png',
    url: '/api/sessions/s1/files/a-retry',
    updatedAt: 't1',
  };

  act(() => render(h(ArtifactContent, { artifact }), root));

  const firstImg = findTag(root, 'img');
  expect(firstImg.src || firstImg.getAttribute('src')).toBe('/api/sessions/s1/files/a-retry?preview=1&v=t1.0');

  await act(async () => {
    firstImg.dispatch('error');
    await flush();
  });

  const retryBtn = findTag(root, 'button');
  expect(retryBtn).not.toBeNull();

  act(() => retryBtn.dispatch('click'));

  const retriedImg = findTag(root, 'img');
  expect(retriedImg).not.toBeNull();
  expect(retriedImg.src || retriedImg.getAttribute('src')).toBe('/api/sessions/s1/files/a-retry?preview=1&v=t1.1');
});

test('provisional artifact without updatedAt omits v= so it is not cached for 1 hour', () => {
  const calls = [];
  globalThis.fetch = async (url, init) => {
    calls.push({ url, init });
    return new Response(null, { status: 200 });
  };

  const artifact = {
    id: 'a-seed',
    name: 'photo.png',
    mime: 'image/png',
    url: '/api/sessions/s1/files/a-seed',
    updatedAt: '',
  };

  act(() => render(h(ArtifactContent, { artifact }), root));

  expect(calls.length).toBe(0);
  const img = findTag(root, 'img');
  expect(img).not.toBeNull();
  expect(img.src || img.getAttribute('src')).toBe('/api/sessions/s1/files/a-seed?preview=1');
});
