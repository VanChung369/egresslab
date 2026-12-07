import { execFileSync } from 'node:child_process';
import { copyFileSync, mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

const desktop = fileURLToPath(new URL('../', import.meta.url));
const logo = join(desktop, 'src/lib/assets/brand/egresslab-logo.svg');
const icons = join(desktop, 'src-tauri/icons');
const output = mkdtempSync(join(tmpdir(), 'egresslab-icons-'));

// The CLI's own entry point through node: Windows has no `yarn` executable, only yarn.cmd, which
// execFileSync cannot start without a shell.
const tauriCli = join(desktop, 'node_modules', '@tauri-apps', 'cli', 'tauri.js');

function tauriIcon(...extra) {
  execFileSync(process.execPath, [tauriCli, 'icon', logo, '--output', output, ...extra], {
    cwd: desktop,
    stdio: 'inherit'
  });
}

try {
  tauriIcon();
  tauriIcon('--png', '1024');
  copyFileSync(join(output, '1024x1024.png'), join(icons, 'icon.png'));
  copyFileSync(join(output, 'icon.ico'), join(icons, 'icon.ico'));
  copyFileSync(join(output, 'icon.icns'), join(icons, 'icon.icns'));
  copyFileSync(logo, join(desktop, 'static/favicon.svg'));
  console.log(`brand: ${icons}/icon.{png,ico,icns} and static/favicon.svg from ${logo}`);
} finally {
  rmSync(output, { recursive: true, force: true });
}
