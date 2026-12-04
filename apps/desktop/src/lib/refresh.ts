export function createRefreshGate() {
  let latest = 0;
  let running = 0;

  return {
    start(quiet: boolean): number | undefined {
      if (quiet && running > 0) return undefined;

      running += 1;
      latest += 1;

      return latest;
    },
    isLatest: (ticket: number) => ticket === latest,
    finish(): void {
      running -= 1;
    }
  };
}

// One read at a time: a refresh asked for while one runs runs once after it, and a quiet poll is
// dropped.
export function createSerialRefresh(read: () => Promise<void>) {
  let running = false;
  let again = false;

  return async function refresh(quiet = false): Promise<void> {
    if (running) {
      if (!quiet) again = true;
      return;
    }
    running = true;
    try {
      do {
        again = false;
        await read();
      } while (again);
    } finally {
      running = false;
    }
  };
}
