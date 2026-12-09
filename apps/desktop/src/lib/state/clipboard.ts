import { expireCopiedSecret } from '$lib/api/transport/native';

type Write = (value: string) => Promise<void>;
type Expire = (value: string) => Promise<unknown>;

const writeText: Write = (value) => navigator.clipboard.writeText(value);

// Rejects when the clipboard refuses the write. The app process clears a copied secret after its
// timeout, or at exit, if the clipboard still holds it and no later secret was copied through the app.
export async function copyText(
  value: string,
  secret = false,
  write: Write = writeText,
  expire: Expire = expireCopiedSecret
): Promise<void> {
  await write(value);
  if (secret) void expire(value).catch(() => undefined);
}
