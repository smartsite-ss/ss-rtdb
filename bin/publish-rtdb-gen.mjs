// Copyright (c) 2025 Smart Site Team
// SPDX-License-Identifier: Apache-2.0
// https://smartsite.top/
// Contact: zkxxa@qq.com, zcwebms@gmail.com

// Generated-file writer for bin\publish-rtdb.bat: patches the packaged conf, emits the start /
// stop / status / rtdbctl wrappers (.bat with CRLF for Windows targets, .sh with LF for Linux
// targets), VERSION.json and SIGN-IN.txt. Keeping every generated file here (instead of echo in
// the .bat) avoids cmd escaping problems and guarantees the required line endings and encodings.

import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

/** Bootstrap administrator baked into every release package (see patchConf). */
const BOOTSTRAP_USERNAME = 'admin';
const BOOTSTRAP_PASSWORD = 'admin';

/* ---------- argument parsing ---------- */

function parseArgs(argv) {
  const options = {
    target: '',
    backends: ['node'],
    active: 'node',
    os: 'win',
    arch: 'amd64',
    port: 0,
    version: '0.0.0',
    tag: '',
    builtAt: new Date().toISOString(),
  };
  for (let index = 2; index < argv.length; index++) {
    const argument = argv[index];
    const eq = argument.indexOf('=');
    let name = eq === -1 ? argument : argument.slice(0, eq);
    let value = eq === -1 ? '' : argument.slice(eq + 1);
    // Support both `--key=value` and `--key value` (the .bat caller quotes values with spaces).
    if (eq === -1 && index + 1 < argv.length && !argv[index + 1].startsWith('--')) {
      value = argv[index + 1];
      index++;
    }
    switch (name) {
      case '--target':
        options.target = value;
        break;
      case '--backends':
        options.backends = value.split(',').map((entry) => entry.trim()).filter(Boolean);
        options.active = options.backends[0];
        break;
      case '--os':
        options.os = value;
        break;
      case '--arch':
        options.arch = value;
        break;
      case '--port': {
        const port = Number.parseInt(value, 10);
        if (Number.isInteger(port) && port > 0 && port < 65536) options.port = port;
        break;
      }
      case '--version':
        options.version = value;
        break;
      case '--tag':
        options.tag = value;
        break;
      case '--built-at':
        options.builtAt = value;
        break;
      default:
        throw new Error(`unknown option: ${argument}`);
    }
  }
  if (options.target === '') throw new Error('--target=<dir> is required');
  return options;
}

/* ---------- writers ---------- */

function writeBat(filePath, lines) {
  // Batch files must be UTF-8 without BOM and use CRLF line endings (cmd.exe ignores a BOM and
  // misparses the first line, and LF-only files render badly in some edit paths).
  writeFileSync(filePath, lines.join('\r\n') + '\r\n', 'utf8');
}

function writeSh(filePath, lines) {
  // Shell scripts must use LF line endings; a CRLF .sh fails to execute on Linux.
  writeFileSync(filePath, lines.join('\n') + '\n', { encoding: 'utf8' });
}

function writeJson(filePath, value) {
  writeFileSync(filePath, JSON.stringify(value, null, 2) + '\n', 'utf8');
}

/* ---------- conf patch ---------- */

function patchConf(target, port) {
  const confPath = join(target, 'conf', 'rtdb-server.json');
  let conf;
  try {
    conf = JSON.parse(readFileSync(confPath, 'utf8'));
  } catch {
    conf = {};
  }
  // Both runtimes serve the shared console bundle from <target>\admin\dist; the configured
  // relative path is resolved against the package root (the start scripts cd there first).
  conf.admin = { ...(conf.admin ?? {}), enabled: true, staticDir: './admin/dist' };
  // Release packages bootstrap a predictable administrator: admin / admin. The bootstrap only runs
  // when the data root has no user store yet, so an existing deployment keeps its accounts.
  conf.auth = { ...(conf.auth ?? {}), bootstrapUsername: BOOTSTRAP_USERNAME, bootstrapPassword: BOOTSTRAP_PASSWORD };
  if (port > 0) conf.port = port;
  writeJson(confPath, conf);
  return confPath;
}

/* ---------- generated scripts ---------- */

function backendBinRelative(backend, os) {
  if (backend === 'go') return os === 'win' ? 'backends\\go\\rtdbctl.exe' : 'backends/go/rtdbctl';
  return 'backends\\node\\rtdb-node\\packages\\cli\\src\\main.ts';
}

function startCommand(backend, os) {
  if (backend === 'go') return os === 'win' ? '"%~dp0..\\backends\\go\\rtdbctl.exe" serve' : 'exec "$ROOT/backends/go/rtdbctl" serve';
  return os === 'win'
    ? 'node "%~dp0..\\backends\\node\\rtdb-node\\packages\\server\\src\\main.ts"'
    : 'exec node "$ROOT/backends/node/rtdb-node/packages/server/src/main.ts"';
}

function emitWindowsScripts(target, options) {
  const binDir = join(target, 'bin');

  for (const backend of options.backends) {
    const name = backend === 'go' ? 'start-go.bat' : 'start-node.bat';
    writeBat(join(binDir, name), [
      '@echo off',
      'REM Copyright (c) 2025 Smart Site Team',
      'REM SPDX-License-Identifier: Apache-2.0',
      'REM https://smartsite.top/',
      'REM Contact: zkxxa@qq.com, zcwebms@gmail.com',
      'REM Generated by bin\\publish-rtdb.bat - do not edit by hand.',
      'REM',
      `REM Start the ${backend} backend of ss-rtdb ${options.version} in the foreground.`,
      'REM Configuration: conf\\rtdb-server.json (auto-loaded), then RTDB_* environment variables.',
      'REM   set RTDB_PORT=6199      override the listen port',
      'REM   set RTDB_DATA_DIR=D:\\rtdb-data   override the data root',
      '',
      'setlocal',
      'cd /d "%~dp0.."',
      startCommand(backend, 'win'),
      'set "EXITCODE=%ERRORLEVEL%"',
      'endlocal & exit /b %EXITCODE%',
      '',
    ]);
    const ctlName = backend === 'go' ? 'rtdbctl-go.bat' : 'rtdbctl-node.bat';
    writeBat(join(binDir, ctlName), [
      '@echo off',
      'REM Copyright (c) 2025 Smart Site Team',
      'REM SPDX-License-Identifier: Apache-2.0',
      'REM https://smartsite.top/',
      'REM Contact: zkxxa@qq.com, zcwebms@gmail.com',
      'REM Generated by bin\\publish-rtdb.bat - do not edit by hand.',
      `REM Wrapper for the ${backend} rtdbctl management CLI.`,
      'REM Offline subcommands (size / repair / restore / archive, retention without days)',
      'REM require the server to be stopped: they take the data root lock (E_DB_LOCKED otherwise).',
      '',
      'setlocal',
      'cd /d "%~dp0.."',
      backend === 'go'
        ? '"%~dp0..\\backends\\go\\rtdbctl.exe" %*'
        : 'node "%~dp0..\\backends\\node\\rtdb-node\\packages\\cli\\src\\main.ts" %*',
      'set "EXITCODE=%ERRORLEVEL%"',
      'endlocal & exit /b %EXITCODE%',
      '',
    ]);
  }

  // `--port` patches the packaged conf, so the generated stop script must default to the same port
  // instead of the built-in 6180.
  const STOP_PORT = options.port > 0 ? options.port : 6180;

  writeBat(join(binDir, 'stop.bat'), [
    '@echo off',
    'REM Copyright (c) 2025 Smart Site Team',
    'REM SPDX-License-Identifier: Apache-2.0',
    'REM https://smartsite.top/',
    'REM Contact: zkxxa@qq.com, zcwebms@gmail.com',
    'REM Generated by bin\\publish-rtdb.bat - do not edit by hand.',
    'REM Stop the ss-rtdb server listening on the configured port (default ' + STOP_PORT + ').',
    '',
    'setlocal enabledelayedexpansion',
    'set "PORT=%RTDB_PORT%"',
    `if "%PORT%"=="" set "PORT=${STOP_PORT}"`,
    'set "FOUND=0"',
    'for /f "tokens=5" %%p in (\'netstat -ano ^| findstr ":%PORT% " ^| findstr /i "LISTENING"\') do (',
    '  set "FOUND=1"',
    '  echo [stop] killing PID %%p on port %PORT%',
    '  taskkill /F /PID %%p >nul 2>nul',
    ')',
    'if "!FOUND!"=="0" echo [stop] nothing listening on port %PORT%.',
    'endlocal',
    'exit /b 0',
    '',
  ]);

  writeBat(join(binDir, 'status.bat'), [
    '@echo off',
    'REM Copyright (c) 2025 Smart Site Team',
    'REM SPDX-License-Identifier: Apache-2.0',
    'REM https://smartsite.top/',
    'REM Contact: zkxxa@qq.com, zcwebms@gmail.com',
    'REM Generated by bin\\publish-rtdb.bat - do not edit by hand.',
    `REM Show the runtime status via the active backend (${options.active}).`,
    '',
    'call "%~dp0' + (options.active === 'go' ? 'rtdbctl-go.bat' : 'rtdbctl-node.bat') + '" status %*',
    'exit /b %ERRORLEVEL%',
    '',
  ]);

  writeBat(join(target, 'start.bat'), [
    '@echo off',
    'REM Copyright (c) 2025 Smart Site Team',
    'REM SPDX-License-Identifier: Apache-2.0',
    'REM https://smartsite.top/',
    'REM Contact: zkxxa@qq.com, zcwebms@gmail.com',
    'REM Generated by bin\\publish-rtdb.bat - do not edit by hand.',
    `REM Start the ACTIVE backend (${options.active}); see bin\\start-*.bat for the other one.`,
    '',
    'call "%~dp0bin\\' + (options.active === 'go' ? 'start-go.bat' : 'start-node.bat') + '"',
    'exit /b %ERRORLEVEL%',
    '',
  ]);
}

function emitShellScripts(target, options) {
  const binDir = join(target, 'bin');

  for (const backend of options.backends) {
    const startName = backend === 'go' ? 'start-go.sh' : 'start-node.sh';
    writeSh(join(binDir, startName), [
      '#!/bin/sh',
      '# Copyright (c) 2025 Smart Site Team',
      '# SPDX-License-Identifier: Apache-2.0',
      '# https://smartsite.top/',
      '# Contact: zkxxa@qq.com, zcwebms@gmail.com',
      '# Generated by bin/publish-rtdb.bat - do not edit by hand.',
      `# Start the ${backend} backend of ss-rtdb ${options.version} in the foreground.`,
      '# Configuration: conf/rtdb-server.json (auto-loaded), then RTDB_* environment variables.',
      '',
      'ROOT="$(cd "$(dirname "$0")/.." && pwd)"',
      'cd "$ROOT"',
      backend === 'go'
        ? 'exec "$ROOT/backends/go/rtdbctl" serve'
        : 'exec node "$ROOT/backends/node/rtdb-node/packages/server/src/main.ts"',
      '',
    ]);
    const ctlName = backend === 'go' ? 'rtdbctl-go.sh' : 'rtdbctl-node.sh';
    writeSh(join(binDir, ctlName), [
      '#!/bin/sh',
      '# Copyright (c) 2025 Smart Site Team',
      '# SPDX-License-Identifier: Apache-2.0',
      '# https://smartsite.top/',
      '# Contact: zkxxa@qq.com, zcwebms@gmail.com',
      '# Generated by bin/publish-rtdb.bat - do not edit by hand.',
      `# Wrapper for the ${backend} rtdbctl management CLI.`,
      '# Offline subcommands require the server to be stopped (data root lock).',
      '',
      'ROOT="$(cd "$(dirname "$0")/.." && pwd)"',
      'cd "$ROOT"',
      backend === 'go'
        ? 'exec "$ROOT/backends/go/rtdbctl" "$@"'
        : 'exec node "$ROOT/backends/node/rtdb-node/packages/cli/src/main.ts" "$@"',
      '',
    ]);
  }

  writeSh(join(binDir, 'stop.sh'), [
    '#!/bin/sh',
    '# Copyright (c) 2025 Smart Site Team',
    '# SPDX-License-Identifier: Apache-2.0',
    '# https://smartsite.top/',
    '# Contact: zkxxa@qq.com, zcwebms@gmail.com',
    '# Generated by bin/publish-rtdb.bat - do not edit by hand.',
    '# Stop the ss-rtdb server processes started by this package.',
    '',
    'pkill -f "rtdbctl serve" 2>/dev/null && echo "[stop] stopped rtdbctl serve" || echo "[stop] no rtdbctl serve process"',
    'pkill -f "packages/server/src/main.ts" 2>/dev/null && echo "[stop] stopped node server" || true',
    '',
  ]);

  writeSh(join(binDir, 'status.sh'), [
    '#!/bin/sh',
    '# Copyright (c) 2025 Smart Site Team',
    '# SPDX-License-Identifier: Apache-2.0',
    '# https://smartsite.top/',
    '# Contact: zkxxa@qq.com, zcwebms@gmail.com',
    '# Generated by bin/publish-rtdb.bat - do not edit by hand.',
    `# Show the runtime status via the active backend (${options.active}).`,
    '',
    'DIR="$(cd "$(dirname "$0")" && pwd)"',
    'exec "$DIR/' + (options.active === 'go' ? 'rtdbctl-go.sh' : 'rtdbctl-node.sh') + '" status "$@"',
    '',
  ]);

  writeSh(join(target, 'start.sh'), [
    '#!/bin/sh',
    '# Copyright (c) 2025 Smart Site Team',
    '# SPDX-License-Identifier: Apache-2.0',
    '# https://smartsite.top/',
    '# Contact: zkxxa@qq.com, zcwebms@gmail.com',
    '# Generated by bin/publish-rtdb.bat - do not edit by hand.',
    `# Start the ACTIVE backend (${options.active}); see bin/start-*.sh for the other one.`,
    '',
    'DIR="$(cd "$(dirname "$0")" && pwd)"',
    'exec "$DIR/bin/' + (options.active === 'go' ? 'start-go.sh' : 'start-node.sh') + '"',
    '',
  ]);
}

/* ---------- VERSION.json ---------- */

function emitVersionJson(target, options) {
  writeJson(join(target, 'VERSION.json'), {
    name: 'ss-rtdb',
    version: options.version,
    tag: options.tag,
    backends: options.backends,
    activeBackend: options.active,
    targetOs: options.os,
    targetArch: options.arch,
    builtAt: options.builtAt,
    layout: {
      backends: 'backends/<backend> (node: rtdb-node sources, go: rtdbctl binary)',
      console: 'admin/dist (served at /admin/, trailing slash required)',
      config: 'conf/rtdb-server.json (admin.staticDir=./admin/dist)',
      start: 'start.bat / start.sh (active backend), bin/start-*.bat / bin/start-*.sh',
      manage: 'bin/rtdbctl-*.bat / bin/rtdbctl-*.sh (status, metrics, backup, user, token, ...)',
      data: 'rtdb-data/ is created on first start next to this package',
    },
  });
}

/* ---------- SIGN-IN.txt ---------- */

function emitSignInNote(target, options) {
  const port = options.port > 0 ? options.port : 6180;
  const lines = [
    `ss-rtdb ${options.version} - release package`,
    '',
    `Web console : http://127.0.0.1:${port}/admin/`,
    `Sign in     : ${BOOTSTRAP_USERNAME} / ${BOOTSTRAP_PASSWORD}`,
    '',
    'The administrator above is created only when the data root (rtdb-data/) has no',
    'user store yet. Change the password after the first sign-in.',
    '',
  ];
  writeFileSync(join(target, 'SIGN-IN.txt'), lines.join('\n'), 'utf8');
}

/* ---------- entry ---------- */

const options = parseArgs(process.argv);
mkdirSync(join(options.target, 'bin'), { recursive: true });
patchConf(options.target, options.port);
if (options.os === 'win') emitWindowsScripts(options.target, options);
if (options.os === 'linux') emitShellScripts(options.target, options);
emitVersionJson(options.target, options);
emitSignInNote(options.target, options);
process.stdout.write(`[gen] generated scripts + conf + VERSION.json + SIGN-IN.txt in ${options.target}\n`);
