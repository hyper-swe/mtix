/** Standalone shadow-root styles for embedded cards (MTIX-219.20). */
export const DECISIONS_CSS = `
:host {
  display: block; min-width: 0; color-scheme: light dark;
  color: var(--mtix-fg, #1a1a1a); background: var(--mtix-bg, #fff);
  font: 1rem/1.55 var(--mtix-font, system-ui, sans-serif);
  --line: var(--mtix-border, #767676);
}
@media (prefers-color-scheme: dark) {
  :host { color: var(--mtix-fg, #f0f0f0); background: var(--mtix-bg, #161616); }
}
* { box-sizing: border-box; min-width: 0; }
.mtix-d-sr { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); }
input:not([type="radio"]):not([type="checkbox"]), textarea {
  color: inherit; background: transparent; border: 1px solid var(--line);
}
button, input, textarea, a { min-height: 24px; min-width: 24px; font: inherit; }
a { display: inline-block; max-width: 100%; color: inherit; text-decoration: underline; }
button { margin: .4rem .5rem .4rem 0; padding: .4rem .9rem; cursor: pointer; max-width: 100%;
  color: inherit; background: transparent; border: 1px solid var(--line); border-radius: .4rem; }
button:hover, .mtix-d-option:hover { background: color-mix(in srgb, currentColor 6%, transparent); }
button[aria-disabled="true"] { border-style: dashed; cursor: not-allowed; }
:focus-visible { outline: 3px solid var(--mtix-focus, currentColor); outline-offset: 3px; }
article { border: 1px solid var(--line); border-radius: .75rem; padding: clamp(1rem, 4vw, 2rem);
  margin: 1rem auto; max-width: 76ch; overflow-wrap: anywhere; }
.mtix-d-quoted, .mtix-d-answer-detail {
  border: 1px solid currentColor; padding: .5rem .75rem; margin-block: .5rem;
  overflow-wrap: anywhere; unicode-bidi: isolate;
}
.mtix-d-field {
  border: 1px solid currentColor; border-radius: .125rem; padding-inline: .25rem;
  -webkit-box-decoration-break: clone; box-decoration-break: clone;
  white-space: pre-wrap; overflow-wrap: anywhere; unicode-bidi: isolate;
}
.mtix-d-answer-detail { white-space: pre-wrap; }
.mtix-d-answer-detail p, .mtix-d-quoted p { unicode-bidi: plaintext; }
article pre { white-space: pre-wrap; }
.mtix-d-table { overflow-x: auto; max-width: 100%; }
.mtix-d-table table { border-collapse: collapse; width: 100%; }
.mtix-d-table :is(th, td) { border: 1px solid var(--line); padding: .4rem; text-align: start; }
article p { margin: .5rem 0; }
article h3 { margin: 0 0 .6rem; line-height: 1.35; }
.mtix-d-list > ul, .mtix-d-list > section > ul, .mtix-d-links { list-style: none; padding: 0; margin: 0; }
.mtix-d-list { max-width: 76ch; margin: auto; overflow-wrap: anywhere; }
.mtix-d-card dl { display: grid; grid-template-columns: minmax(5em, 24%) 1fr; gap: .45rem 1rem; }
dt, .mtix-d-why { font-weight: 600; }
article dd, article label, article pre, article fieldset { max-width: 100%; overflow-wrap: anywhere; }
dd { margin: 0; }
.mtix-d-card section, fieldset { margin: 2rem 0 0; padding: 0; border: 0; min-inline-size: 0; }
.mtix-d-card section > h3, legend { font-size: .95rem; font-weight: 750; letter-spacing: .07em;
  text-transform: uppercase; padding: 0; }
.mtix-d-card section[aria-label="Question"] h2 { font-size: clamp(1.5rem, 4vw, 2rem); line-height: 1.25; margin: 0; }
.mtix-d-card section[aria-label="Context"] :is(h1,h2,h3,h4,h5,h6) { font-size: 1.1rem; }
.mtix-d-card section[aria-label="Timeline"] { font-size: .9rem; padding-top: 1rem; border-top: 1px solid var(--line); }
.mtix-d-error, .mtix-d-confirm, .mtix-d-card .mtix-d-conflict { border: 2px solid currentColor; padding: 1rem; }
.mtix-d-card .mtix-d-conflict { border-style: dashed; }
.mtix-d-meta, .mtix-d-host { color: var(--mtix-muted, inherit); font-size: .95em; }
label { display: block; margin: .8rem 0; }
.mtix-d-option { display: grid; grid-template-columns: 24px minmax(0, 1fr); gap: .8rem;
  border: 1px solid var(--line); border-radius: .6rem; padding: 1rem; cursor: pointer; }
.mtix-d-option:has(:checked) { box-shadow: inset 0 0 0 2px currentColor; }
.mtix-d-option input { margin: 0; width: 24px; height: 24px; }
.mtix-d-details > * { display: block; margin-top: .4rem; }
textarea, input[type="text"], input[type="url"] { width: 100%; padding: .5rem; }
textarea { min-height: 5rem; resize: vertical; }
@media (prefers-reduced-motion: reduce) { * { animation: none !important; transition: none !important; } }
`;
