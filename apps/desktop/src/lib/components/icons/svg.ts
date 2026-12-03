export function svgParts(file: string): { viewBox: string; body: string } {
  return {
    viewBox: /viewBox="([^"]+)"/.exec(file)?.[1] ?? '0 0 24 24',
    body: file.replace(/^[\s\S]*?<svg[^>]*>|<\/svg>\s*$/g, '').trim()
  };
}
