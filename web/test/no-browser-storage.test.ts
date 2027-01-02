// SPDX-License-Identifier: Apache-2.0
// No source of the web UI may name a browser storage API, and
// no-browser-storage.setup.ts makes each of them throw while tests run.
import { describe, expect, it } from 'vitest';
import page from '../index.html?raw';

const BANNED = new RegExp(
  [
    /\b(?:localStorage|sessionStorage|indexedDB|webkitIndexedDB|mozIndexedDB|msIndexedDB|caches|cookieStore|openDatabase)\b/,
    /\bdocument\s*!?\s*(?:\??\.\s*cookie\b|(?:\?\.\s*)?\[\s*['"`]cookie['"`]\s*\])/,
  ]
    .map((r) => r.source)
    .join('|'),
  'g',
);

/** Every banned reference in a file, as "file:line: reference". */
const scan = (file: string, source: string) =>
  [...source.matchAll(BANNED)].map((m) => `${file}:${source.slice(0, m.index).split('\n').length}: ${m[0]}`);

const sources: Record<string, string> = {
  '../index.html': page,
  ...import.meta.glob<string>('../src/**/*', { query: '?raw', import: 'default', eager: true, exhaustive: true }),
};

describe('the sources', () => {
  it('are all read, as they were written', () => {
    expect(Object.keys(sources)).toEqual(expect.arrayContaining(['../index.html', '../src/index.tsx', '../src/client.ts']));
    expect(sources['../index.html']).toContain('<main id="root"');
    expect(sources['../src/index.tsx']).toMatch(/^import .* from '/m);
  });

  it('use no browser storage', () => {
    expect(Object.entries(sources).flatMap(([file, source]) => scan(file.replace('../', 'web/'), source))).toEqual([]);
  });
});

describe('the scanner', () => {
  it.each([
    'localStorage.setItem("a", "b")',
    'window.sessionStorage',
    "window['localStorage']",
    'window["sessionStorage"]',
    'globalThis[`indexedDB`]',
    'const { indexedDB: db } = window',
    'window.webkitIndexedDB',
    'window.mozIndexedDB',
    'window.msIndexedDB',
    'await caches.open("a")',
    'cookieStore.get("a")',
    'openDatabase("a", "1", "a", 1)',
    'document.cookie = "a=b"',
    'document?.cookie',
    'document!.cookie',
    'document\n  .cookie',
    "document['cookie']",
    'document?.["cookie"]',
  ])('catches %j', (line) => {
    expect(scan('a.ts', `// first\n${line}\n`)).toEqual([expect.stringMatching(/^a\.ts:2: /)]);
  });

  it('leaves other names alone', () => {
    expect(scan('a.ts', "import './storage'; cached(cookies, document.title, storageUsage)")).toEqual([]);
  });
});

describe('the runtime trap', () => {
  const scopes = { globalThis, window, 'document.defaultView': document.defaultView! } as unknown as Record<string, Record<string, unknown>>;
  const names = ['localStorage', 'sessionStorage', 'indexedDB', 'caches', 'cookieStore', 'openDatabase'];

  it.each(Object.keys(scopes).flatMap((scope) => names.map((name) => [scope, name])))('refuses %s.%s', (scope, name) => {
    expect(() => scopes[scope][name]).toThrow(`${name} is browser storage, which is banned`);
    expect(() => {
      scopes[scope][name] = {};
    }).toThrow(`${name} is browser storage, which is banned`);
  });

  it('refuses document.cookie', () => {
    const banned = 'document.cookie is browser storage, which is banned';
    expect(() => document.cookie).toThrow(banned);
    expect(() => {
      document.cookie = 'a=b';
    }).toThrow(banned);
    expect(() => new Document().cookie).toThrow(banned);
  });
});
