import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join, relative } from 'node:path';
import { fileURLToPath } from 'node:url';
import { en } from '../src/lib/i18n/messages/en.ts';
import { vi } from '../src/lib/i18n/messages/vi.ts';

const root = fileURLToPath(new URL('..', import.meta.url));
const dictionaries = { en, vi };
const allowedText = new Set(['EgressLab']);
const problems = [];

const placeholders = (text) =>
  [...text.matchAll(/\{(\w+)\}/g)]
    .map((m) => m[1])
    .sort()
    .join(',');

for (const [name, messages] of Object.entries(dictionaries)) {
  for (const key of Object.keys(en)) {
    if (typeof messages[key] !== 'string' || messages[key].trim() === '') {
      problems.push(`${name}: missing ${key}`);
    } else if (placeholders(messages[key]) !== placeholders(en[key])) {
      problems.push(`${name}: placeholders of ${key} differ from en`);
    }
  }

  for (const key of Object.keys(messages)) {
    if (!(key in en)) problems.push(`${name}: unknown key ${key}`);
  }
}

function svelteFiles(dir) {
  return readdirSync(dir).flatMap((entry) => {
    const path = join(dir, entry);
    if (statSync(path).isDirectory()) return svelteFiles(path);
    return path.endsWith('.svelte') ? [path] : [];
  });
}

for (const file of svelteFiles(join(root, 'src'))) {
  let markup = readFileSync(file, 'utf8')
    .replace(/<script[\s\S]*?<\/script>/g, '')
    .replace(/<style[\s\S]*?<\/style>/g, '');

  while (/\{[^{}]*\}/.test(markup)) markup = markup.replace(/\{[^{}]*\}/g, ' ');

  for (const match of markup.matchAll(/>([^<>{}]*)</g)) {
    const text = match[1].trim();
    if (/\p{L}{2,}/u.test(text) && !allowedText.has(text)) {
      problems.push(`${relative(root, file)}: hardcoded text "${text}"`);
    }
  }

  for (const match of markup.matchAll(/\b(title|aria-label|placeholder|alt)="([^"]*)"/g)) {
    if (/\p{L}{2,}/u.test(match[2])) {
      problems.push(`${relative(root, file)}: hardcoded ${match[1]} "${match[2]}"`);
    }
  }
}

if (problems.length > 0) {
  console.error(problems.join('\n'));
  process.exit(1);
}

console.log(`i18n: ${Object.keys(en).length} keys in ${Object.keys(dictionaries).join(', ')}`);
