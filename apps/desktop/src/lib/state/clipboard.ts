import { ApiError, clientErrorCodes } from '$lib/api/errors';
import { copySecret } from '$lib/api/transport/native';

type Write = (value: string) => Promise<void>;

const writeText: Write = (value) => navigator.clipboard.writeText(value);

// Rejects when the clipboard refuses the write. A secret is written by the app process, which clears
// it after its timeout, or at exit, if the clipboard still holds it and no later secret was copied
// through the app. Outside the desktop app (the vite dev server) the webview writes it, with no expiry.
export async function copyText(
  value: string,
  secret = false,
  write: Write = writeText,
  writeSecret: Write = copySecret
): Promise<void> {
  if (!secret) return write(value);
  try {
    await writeSecret(value);
  } catch (error) {
    if (!(error instanceof ApiError) || error.code !== clientErrorCodes.desktopRequired)
      throw error;
    await write(value);
  }
}
