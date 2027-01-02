// SPDX-License-Identifier: Apache-2.0
// Makes every use of browser storage fail, in every test. The UI runs inside
// Scope's web views, which can be reset at any time and share nothing between
// devices, so what should be kept belongs in the service's database.

const refuse = (target: object, name: string, api: string) => {
  const fail = () => {
    throw new Error(`${api} is browser storage, which is banned in WorkFort web UIs: keep state in the service's database`);
  };
  // Configurable, because Vitest deletes its globals when a test file is done.
  Object.defineProperty(target, name, { configurable: true, enumerable: false, get: fail, set: fail });
};

// Vitest copies jsdom's globals to globalThis. jsdom's own window is another
// object, which document.defaultView leads to.
for (const scope of new Set<object>([globalThis, window, document.defaultView!])) {
  for (const name of ['localStorage', 'sessionStorage', 'indexedDB', 'caches', 'cookieStore', 'openDatabase']) {
    refuse(scope, name, name);
  }
}
for (const target of [Document.prototype, document]) refuse(target, 'cookie', 'document.cookie');
