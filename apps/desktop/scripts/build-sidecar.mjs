import { execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, renameSync, rmSync } from 'node:fs';
import { basename, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const moduleDir = fileURLToPath(new URL('../../../services/controller/', import.meta.url));
const outputDir = fileURLToPath(new URL('../src-tauri/binaries/', import.meta.url));
const { version } = JSON.parse(readFileSync(new URL('../package.json', import.meta.url), 'utf8'));

// Tauri names the target it builds for its hooks; a standalone run builds for the Rust host.
const triple =
  process.env.TAURI_ENV_TARGET_TRIPLE ||
  execFileSync('rustc', ['-vV'], { encoding: 'utf8' })
    .match(/^host: (.+)$/m)?.[1]
    ?.trim();

if (!triple) {
  throw new Error('Could not determine Rust target triple');
}

mkdirSync(outputDir, { recursive: true });

// The acceptance hook (-tags acceptancelinger) can come in through GOFLAGS, also one set with
// `go env -w`; only a build that asks for it may keep it.
function refuseAcceptanceHook(output) {
  const info = execFileSync('go', ['version', '-m', output], { cwd: moduleDir, encoding: 'utf8' });
  if (/acceptancelinger/.test(info) && process.env.EGRESSLAB_ACCEPTANCE_BUILD !== '1') {
    throw new Error(
      `${output} was built with the acceptance hook; set EGRESSLAB_ACCEPTANCE_BUILD=1 only for an acceptance run`
    );
  }
}

const build = (goos, goarch, output) => {
  execFileSync(
    'go',
    [
      'build',
      '-trimpath',
      '-ldflags',
      `-X github.com/VanChung369/egresslab/services/controller/internal/control.Version=${version}`,
      '-o',
      output,
      './cmd/egresslab-controller'
    ],
    {
      cwd: moduleDir,
      env: { ...process.env, GOOS: goos, GOARCH: goarch, CGO_ENABLED: '0' },
      stdio: 'inherit'
    }
  );
  refuseAcceptanceHook(output);
};

function stageSidecars(buildArtifacts) {
  const stage = mkdtempSync(join(outputDir, '.controller-'));
  try {
    const names = buildArtifacts(stage);
    const paths = names.map((name) => {
      const path = join(outputDir, basename(name));
      renameSync(name, path);
      return path;
    });
    console.log(`Controller sidecar built: ${paths.join(', ')}`);
  } finally {
    rmSync(stage, { recursive: true, force: true });
  }
}

// A universal macOS app needs one sidecar holding both architectures, and Tauri builds the Rust
// app once per architecture, each needing its own sidecar too.
if (triple === 'universal-apple-darwin') {
  stageSidecars((stage) => {
    const arm64 = join(stage, 'egresslab-controller-aarch64-apple-darwin');
    const amd64 = join(stage, 'egresslab-controller-x86_64-apple-darwin');
    const binary = join(stage, `egresslab-controller-${triple}`);
    build('darwin', 'arm64', arm64);
    build('darwin', 'amd64', amd64);
    execFileSync('lipo', ['-create', '-output', binary, arm64, amd64]);
    return [arm64, amd64, binary];
  });
  process.exit(0);
}

const goos = triple.includes('-apple-darwin')
  ? 'darwin'
  : triple.includes('-windows-')
    ? 'windows'
    : triple.includes('-linux-')
      ? 'linux'
      : undefined;

const goarch = triple.startsWith('x86_64-')
  ? 'amd64'
  : triple.startsWith('aarch64-')
    ? 'arm64'
    : undefined;

if (!goos || !goarch) {
  throw new Error(`Unsupported target: ${triple}`);
}

const extension = goos === 'windows' ? '.exe' : '';
stageSidecars((stage) => {
  const binary = join(stage, `egresslab-controller-${triple}${extension}`);
  build(goos, goarch, binary);
  return [binary];
});
