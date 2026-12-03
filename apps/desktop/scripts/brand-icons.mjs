import { execFileSync } from 'node:child_process';
import { copyFileSync, mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const logo = 'src/lib/assets/brand/egresslab-logo.svg';
const icons = 'src-tauri/icons';
const output = mkdtempSync(join(tmpdir(), 'egresslab-icons-'));

function tauriIcon(...extra) {
  execFileSync('yarn', ['-s', 'tauri', 'icon', logo, '--output', output, ...extra], {
    stdio: 'ignore'
  });
}

try {
  tauriIcon();
  tauriIcon('--png', '1024');
  copyFileSync(join(output, '1024x1024.png'), join(icons, 'icon.png'));
  copyFileSync(join(output, 'icon.ico'), join(icons, 'icon.ico'));
  copyFileSync(join(output, 'icon.icns'), join(icons, 'icon.icns'));
  copyFileSync(logo, 'static/favicon.svg');
  console.log(`brand: ${icons}/icon.{png,ico,icns} and static/favicon.svg from ${logo}`);
} finally {
  rmSync(output, { recursive: true, force: true });
}
