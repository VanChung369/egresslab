export const shownSecretMs = 30_000;

// A shown password hides again after shownSecretMs. Returns the cancel, for an $effect's cleanup.
export function hideLater(hide: () => void): () => void {
  const timer = window.setTimeout(hide, shownSecretMs);
  return () => window.clearTimeout(timer);
}
