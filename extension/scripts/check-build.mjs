// Post-build checks for the MV3 package: the files the manifest names exist, the injected content script is a
// classic script (no import/export, chrome.scripting cannot load modules), and the theme copy matches the web one.
import { existsSync, readFileSync } from 'node:fs';

const fail = (m) => {
  console.error(`check-build: ${m}`);
  process.exit(1);
};
const manifest = JSON.parse(readFileSync('dist/manifest.json', 'utf8'));
for (const f of [manifest.background.service_worker, manifest.side_panel.default_path, 'content-script.js']) {
  if (!existsSync(`dist/${f}`)) fail(`missing dist/${f}`);
}
const cs = readFileSync('dist/content-script.js', 'utf8');
if (/^\s*(import|export)\b/m.test(cs)) fail('content-script.js must not contain import/export statements');
const strip = (s) => s.slice(s.indexOf('export const theme'));
if (
  existsSync('../web/src/theme.ts') &&
  strip(readFileSync('../web/src/theme.ts', 'utf8')) !== strip(readFileSync('src/shared/theme.ts', 'utf8'))
) {
  fail('src/shared/theme.ts differs from web/src/theme.ts');
}
console.log('check-build: ok');
