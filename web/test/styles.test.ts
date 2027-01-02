// The theme colours the current link of the menu, its icon and its count: some
// skins fill it with the colour of the text. A colour of ours would hide it.
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { mount, unmount } from '../src/index';
import { CSS } from '../src/styles';

vi.mock('@voidable/model-viewer', () => ({}));

let el: HTMLElement;
let sheet: HTMLStyleElement;

beforeEach(() => {
  vi.stubGlobal('fetch', async () => new Response(JSON.stringify({ printers: [{ printer_id: 'a', display_name: 'Workshop' }] })));
  sheet = document.createElement('style');
  sheet.textContent = CSS;
  el = document.createElement('main');
  document.head.append(sheet);
  document.body.append(el);
});
afterEach(() => {
  unmount(el);
  el.remove();
  sheet.remove();
  vi.unstubAllGlobals();
});

/** The selectors of our own rules that give this element a colour. */
const colouring = (target: Element) => {
  const found: string[] = [];
  const read = (rules: CSSRuleList) => {
    for (const rule of rules) {
      if ('selectorText' in rule) {
        const { selectorText, style } = rule as CSSStyleRule;
        if (style.getPropertyValue('color') && target.matches(selectorText)) found.push(selectorText);
      } else if ('cssRules' in rule) read(rule.cssRules as CSSRuleList);
    }
  };
  read(sheet.sheet!.cssRules);
  return found;
};

it.each(['', '/queue', '/files', '/storage'])('leaves the colours of the current link to the theme at "%s"', async (route) => {
  mount(el, { connected: true, route: `/replicator${route}` });
  await vi.waitFor(() => expect(el.querySelector('nav .rp-count')).not.toBeNull());
  const current = el.querySelectorAll('nav a[aria-current="page"]');
  expect(current.length).toBe(1);
  expect([current[0]!, ...current[0]!.querySelectorAll('*')].flatMap(colouring)).toEqual([]);
});

it('gives every other link the colour of the text around it', async () => {
  mount(el, { connected: true, route: '/replicator' });
  await vi.waitFor(() => expect(el.querySelector('a.rp-row')).not.toBeNull());
  for (const link of el.querySelectorAll('a:not([aria-current])')) expect(colouring(link)).toEqual(['.rp-app a:not([aria-current])']);
  unmount(el);
  mount(el, { connected: true, route: '/replicator/printers/a' });
  await vi.waitFor(() => expect(el.querySelector('a.rp-back')).not.toBeNull());
  expect(colouring(el.querySelector('a.rp-back')!)).toEqual(['.rp-app a:not([aria-current])']);
});
