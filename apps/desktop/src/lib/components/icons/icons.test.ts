import { describe, expect, it } from 'vitest';
import { render } from 'svelte/server';
import Icon from './Icon.svelte';
import { icons, type IconName } from '.';
import source from './index.ts?raw';

const repoIcons = import.meta.glob<string>('$lib/assets/icons/*.svg', {
  query: '?raw',
  import: 'default',
  eager: true
});

const repoIconByName = new Map(
  Object.entries(repoIcons).map(([path, svg]) => [path.replace(/^.*\/|\.svg$/g, ''), svg])
);

const names = Object.keys(icons) as IconName[];

function svgTag(props: { name: IconName; label?: string }): string {
  return /<svg\b[^>]*>/.exec(render(Icon, { props }).body)?.[0] ?? '';
}

describe('icons', () => {
  it('are imported only as raw repo SVG files', () => {
    const imports = source.split('\n').filter((line) => /^\s*import\b/.test(line));
    const rawRepoImport = /^import \w+ from '\$lib\/assets\/icons\/[a-z0-9-]+\.svg\?raw';$/;

    expect(imports.filter((line) => !rawRepoImport.test(line))).toEqual([]);
    expect(imports).toHaveLength(names.length);
  });

  it.each(names)('%s is the repo file of the same name', (name) => {
    expect(icons[name]).toBe(repoIconByName.get(name));
  });

  it.each(names)('%s without a label is hidden from assistive technology', (name) => {
    const tag = svgTag({ name });

    expect(tag).toContain('aria-hidden="true"');
    expect(tag).not.toMatch(/\brole=|\baria-label=/);
  });

  it('with a label is an image named by it', () => {
    const [name] = names;
    const tag = svgTag({ name, label: 'Copied' });

    expect(tag).toContain('role="img"');
    expect(tag).toContain('aria-label="Copied"');
    expect(tag).not.toContain('aria-hidden');
  });
});
