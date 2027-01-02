// The layout of the pages. It goes by the room that the app has, not by the
// window, as Scope may show its own menu beside it. Colours and sizes are the theme's.
export const CSS = `
.rp-app {
  container: rp-app / inline-size;
  display: flex;
  flex: 1 1 0;
  flex-direction: column;
  min-block-size: 0;
  min-inline-size: 0;
  color: var(--void-color-text);
}
[class^="rp-"] { box-sizing: border-box; }
:is(article.rp-page, .rp-printers) :is(h1, h2, h3, p) { margin: 0; }
.rp-app a { text-decoration: none; }
/* The theme colours the current link of the menu: a skin may fill it with the colour of the text. */
.rp-app a:not([aria-current]) { color: inherit; }
.rp-app a:focus-visible, .rp-hamburger:focus-visible { outline: var(--void-focus-ring-width) solid var(--void-focus-ring-color); outline-offset: -2px; }
.rp-frame { display: flex; flex: 1 1 0; min-block-size: 0; min-inline-size: 0; }
.rp-frame > void-sidebar { block-size: auto; gap: var(--void-space-5); padding: var(--void-space-5) var(--void-space-3); overflow-y: auto; }
.rp-brand { display: flex; align-items: center; gap: var(--void-space-3); padding-inline: var(--void-space-3); font-size: var(--void-text-lg); font-weight: 600; }
.rp-hamburger { display: none; padding: var(--void-space-2); margin: calc(-1 * var(--void-space-2)); border: 0; background: none; color: inherit; cursor: pointer; }
.rp-app .rp-sections a { display: flex; align-items: center; gap: var(--void-space-3); min-block-size: 2.5rem; }
.rp-count { margin-inline-start: auto; font-variant-numeric: tabular-nums; }
.rp-main { container: rp-main / inline-size; flex: 1 1 0; min-inline-size: 0; overflow-y: auto; }
.rp-page { display: grid; gap: var(--void-space-4); align-content: start; padding: var(--void-space-6) var(--void-space-8) var(--void-space-10); min-inline-size: 0; }
.rp-page > * { min-inline-size: 0; }
:is(article.rp-page, .rp-printers) h1 { font-size: var(--void-text-2xl); font-weight: 600; line-height: 1.25; letter-spacing: -.01em; overflow-wrap: anywhere; }
.rp-box h2 { font-size: var(--void-text-md); font-weight: 600; line-height: 1.4; }
.rp-muted { color: var(--void-color-text-secondary); font-size: var(--void-text-sm); }
.rp-warn { color: var(--void-color-caution); font-size: var(--void-text-sm); }
.rp-narrow { display: none; }
.rp-box { border: 1px solid var(--void-color-border); border-radius: var(--void-container-radius); padding: var(--void-space-5); min-inline-size: 0; }

.rp-head { display: flex; align-items: center; justify-content: space-between; gap: var(--void-space-4); }
.rp-head > :first-child { min-inline-size: 0; }
.rp-search { position: relative; inline-size: 17.5rem; flex: none; }
.rp-search > svg { position: absolute; inset-inline-start: .75rem; inset-block-start: 50%; transform: translateY(-50%); z-index: 1; color: var(--void-color-text-secondary); pointer-events: none; }
.rp-search input { padding-inline-start: 2.5rem; }
.rp-list { list-style: none; margin: 0; padding: 0; border: 1px solid var(--void-color-border); border-radius: var(--void-container-radius); overflow: hidden; }
.rp-list > li + li { border-block-start: 1px solid var(--void-color-border); }
.rp-row { display: grid; grid-template-columns: minmax(0, 2fr) 8rem minmax(0, 3.5fr) 6rem 1.25rem; align-items: center; gap: var(--void-space-4); padding: var(--void-space-3) var(--void-space-5); min-block-size: 4.5rem; }
a.rp-row:hover { background: var(--void-color-bg-hover); }
.rp-columns { min-block-size: 0; padding-block: 0; margin-block-end: calc(-1 * var(--void-space-2)); }
.rp-columns > :nth-child(4), .rp-hours { text-align: end; font-variant-numeric: tabular-nums; }
.rp-name { font-weight: 600; overflow-wrap: anywhere; }
.rp-print { display: grid; gap: var(--void-space-2); min-inline-size: 0; }
.rp-line { display: flex; align-items: baseline; justify-content: space-between; gap: var(--void-space-3); min-inline-size: 0; }
.rp-line > :first-child { min-inline-size: 0; overflow-wrap: anywhere; }
.rp-line > :last-child:not(:first-child) { flex: none; }

.rp-back { display: inline-flex; align-items: center; gap: var(--void-space-1); margin-inline-start: -.3rem; }
.rp-app .rp-back:hover { color: var(--void-color-text); }
.rp-crumbs { display: flex; flex-wrap: wrap; align-items: center; gap: var(--void-space-3); }
.rp-title { display: flex; flex-wrap: wrap; align-items: baseline; gap: 0 var(--void-space-3); }
.rp-notice { --void-alert-border-width: 1px; }
.rp-app .rp-notice { display: flex; flex-direction: row; align-items: center; gap: var(--void-space-4); padding: var(--void-space-4) var(--void-space-5); }
.rp-notice > svg { color: var(--void-color-caution); }
.rp-notice[color="error"] > svg { color: var(--void-color-error); }
.rp-notice > div { flex: 1 1 0; min-inline-size: 0; }
.rp-app .rp-notice > void-alert-actions { margin: 0; flex: none; }

.rp-current { display: flex; align-items: center; gap: var(--void-space-6); }
.rp-picture { flex: 0 0 8.5rem; margin-block: calc(-1 * var(--void-space-2)); }
.rp-doing { flex: 1 1 0; min-inline-size: 0; display: grid; gap: var(--void-space-2); }
.rp-bar { display: flex; align-items: center; gap: var(--void-space-3); font-variant-numeric: tabular-nums; }
.rp-bar > void-progress { flex: 1 1 0; }
.rp-heat { display: flex; gap: var(--void-space-6); flex: none; }
.rp-heat strong { display: block; font-size: var(--void-text-xl); font-weight: 600; line-height: 1.2; font-variant-numeric: tabular-nums; }

.rp-spools { display: grid; gap: var(--void-space-3); }
.rp-slots { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: var(--void-space-3); list-style: none; margin: 0; padding: 0; }
.rp-slot { display: grid; align-content: start; gap: var(--void-space-3); min-block-size: 8.25rem; padding: var(--void-space-3) var(--void-space-4); border: 1px solid var(--void-color-border); border-radius: var(--void-container-radius); min-inline-size: 0; }
.rp-slot[data-used] { border-color: var(--void-color-info); }
.rp-slot .void-progress-track { block-size: .375rem; }
.rp-slot void-progress:not([color="caution"]) .void-progress-fill { background: var(--void-color-text-secondary); }
.rp-slot .rp-line { flex-wrap: wrap; gap: 0 var(--void-space-2); }
.rp-slot void-state { font-size: var(--void-text-sm); }
.rp-filament { display: flex; align-items: center; gap: var(--void-space-3); overflow-wrap: anywhere; line-height: 1.35; }
.rp-filament > :last-child { min-inline-size: 0; }
.rp-swatch { flex: none; inline-size: 1.75rem; block-size: 1.75rem; border-radius: 50%; border: 1px solid var(--void-color-border-control, var(--void-color-text-muted)); }

.rp-cards { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: var(--void-space-4); }
.rp-card { display: grid; align-content: center; gap: var(--void-space-1); padding-block: var(--void-space-4); }
.rp-card > strong { font-size: var(--void-text-2xl); font-weight: 600; line-height: 1.2; letter-spacing: -.01em; }
.rp-unknown { color: var(--void-color-text-secondary); font-size: var(--void-text-base); font-weight: 400; line-height: 1.4; }
.rp-lost > span { white-space: nowrap; }
.rp-lost > .rp-change { display: block; }

.rp-charts { display: grid; grid-template-columns: minmax(0, 1.55fr) minmax(0, 1fr); gap: var(--void-space-4); }
.rp-charts[data-alone] { grid-template-columns: minmax(0, 1fr); }
.rp-charts > .rp-box { display: grid; align-content: start; gap: var(--void-space-3); }
.rp-chart { position: relative; padding-block-start: var(--void-space-4); }
.rp-chart [class*="chart-tooltip"] { visibility: hidden; }
.rp-unit { position: absolute; inset-block-start: -.5rem; inset-inline-start: 0; }
.rp-tip { position: absolute; inset-block-start: 0; z-index: 1; transform: translateX(-50%); padding: var(--void-space-1) var(--void-space-3); border: 1px solid var(--void-color-border-strong, var(--void-color-border)); border-radius: var(--void-radius-md); background: var(--void-color-bg-elevated, var(--void-color-bg)); font-size: var(--void-text-sm); white-space: nowrap; pointer-events: none; }
.rp-tip > strong { display: block; font-weight: 600; }
.rp-people { display: grid; gap: var(--void-space-3); list-style: none; margin: 0; padding: 0; }
.rp-people > li { display: grid; grid-template-columns: 1.75rem minmax(0, 7rem) minmax(0, 1fr) minmax(3rem, max-content); align-items: center; gap: var(--void-space-3); }
.rp-people > li > :last-child { text-align: end; font-variant-numeric: tabular-nums; }
.rp-person { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.rp-app .rp-people void-avatar { inline-size: 1.75rem; block-size: 1.75rem; color: #111; font-size: var(--void-text-xs); font-weight: 600; }
.rp-app void-avatar[data-hue="0"] { background: #7dd3fc; }
.rp-app void-avatar[data-hue="1"] { background: #fca5a5; }
.rp-app void-avatar[data-hue="2"] { background: #c4b5fd; }
.rp-app void-avatar[data-hue="3"] { background: #fcd34d; }
.rp-app void-avatar[data-hue="4"] { background: #86efac; }
.rp-app void-avatar[data-hue="5"] { background: #f9a8d4; }

.rp-tasks > ul { list-style: none; margin: var(--void-space-2) 0 0; padding: 0; }
.rp-tasks li { display: flex; align-items: center; justify-content: space-between; gap: var(--void-space-4); padding-block: var(--void-space-3); }
.rp-tasks li + li { border-block-start: 1px solid var(--void-color-border); }
.rp-tasks li:last-child { padding-block-end: 0; }
.rp-tasks li > :first-child { min-inline-size: 0; overflow-wrap: anywhere; }
.rp-tasks li > void-button { flex: none; }
.rp-tasks li > p { flex: 0 1 26rem; text-align: end; }

.rp-app .rp-code void-input input { font-family: var(--void-font-mono); }
.rp-code-warn { color: var(--void-color-caution); }

@container rp-main (max-width: 52rem) {
  .rp-cards { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .rp-card { align-content: start; }
  .rp-slots { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .rp-charts { grid-template-columns: minmax(0, 1fr); }
  .rp-current { flex-wrap: wrap; }
  .rp-picture { display: none; }
  .rp-doing { flex-basis: 100%; }
}
/* Here the readout of the slider would cover the model, and the line below says where the print is. */
@container rp-main (max-width: 640px) {
  .rp-scrubber:not([data-used]) > output { opacity: 0; }
}
@container rp-app (max-width: 48rem) {
  .rp-frame { flex-direction: column; }
  .rp-app .rp-frame > void-sidebar, .rp-frame > void-sidebar { inline-size: auto; flex: none; gap: 0; padding: var(--void-space-4); border: 0; background: none; overflow: visible; }
  .rp-hamburger { display: inline-flex; }
  .rp-brand > svg { display: none; }
  .rp-brand { padding: 0; }
  .rp-sections:not([data-open]) { display: none; }
  .rp-sections { padding-block-start: var(--void-space-3); }
  .rp-app .rp-sections a { min-block-size: 2.75rem; }
  .rp-page { padding: var(--void-space-3) var(--void-space-4) var(--void-space-8); }
  .rp-wide { display: none; }
  .rp-narrow { display: revert; }
  .rp-box { padding: var(--void-space-4); }
  .rp-printers > .rp-head { display: grid; justify-content: stretch; align-items: stretch; gap: var(--void-space-4); }
  .rp-printers > .rp-head > .rp-search { inline-size: auto; }
  .rp-columns, .rp-row > .rp-print, .rp-row > .rp-hours { display: none; }
  .rp-list { margin-inline: calc(-1 * var(--void-space-4)); border: 0; border-radius: 0; }
  .rp-row { grid-template-columns: minmax(0, 1fr) auto 1.25rem; gap: var(--void-space-3); padding-inline: var(--void-space-4); }
  .rp-head { align-items: flex-end; }
  .rp-title { display: grid; }
  .rp-app .rp-notice { flex-wrap: wrap; align-items: flex-start; }
  .rp-app .rp-notice > void-alert-actions { flex-basis: 100%; }
  .rp-app .rp-notice > void-alert-actions > * { inline-size: 100%; }
  .rp-current { gap: var(--void-space-4); }
  .rp-doing > .rp-line { display: grid; gap: 0; }
  .rp-heat { flex: 1 1 100%; justify-content: space-between; }
  .rp-current > void-button { inline-size: 100%; }
  .rp-slot { padding: var(--void-space-3); }
  .rp-filament { gap: var(--void-space-2); }
  .rp-lost > span:not(.rp-wide) { display: block; }
  .rp-card > strong { font-size: var(--void-text-xl); }
  .rp-people > li { grid-template-columns: 1.75rem minmax(0, 5.5rem) minmax(0, 1fr) minmax(3rem, max-content); }
}
@media (max-width: 48rem) {
  .rp-code void-dialog-actions { display: flex; flex-wrap: wrap; }
  .rp-code void-dialog-actions > void-button { flex: 1 1 8rem; }
}
`;

let installed: CSSStyleSheet | undefined;

/** Puts the layout on the page, once for all mounts. A sheet of its own needs no exception from a content security policy. */
export function installStyles(): void {
  if (typeof CSSStyleSheet === 'undefined' || !('replaceSync' in CSSStyleSheet.prototype) || !('adoptedStyleSheets' in document)) return;
  if (!installed) {
    installed = new CSSStyleSheet();
    installed.replaceSync(CSS);
  }
  if (!document.adoptedStyleSheets.includes(installed)) document.adoptedStyleSheets = [...document.adoptedStyleSheets, installed];
}
