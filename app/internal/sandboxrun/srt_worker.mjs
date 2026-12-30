// Persistent Node.js sidecar worker driving `@anthropic-ai/sandbox-runtime` (srt)
// programmatically via `SandboxManager`. Embedded in `agent-lite` and launched by
// `internal/sandboxrun` so `agent-lite serve` keeps the HTTP/SOCKS5 Mux proxy and
// Linux `bwrap` + `socat` + `apply-seccomp` BPF bridges warm across tool calls.

import * as fs from 'node:fs';
import * as net from 'node:net';
import * as os from 'node:os';
import * as path from 'node:path';
import * as readline from 'node:readline';
import { spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';

// Reserve stdout exclusively for NDJSON RPC frames; route any library console.log
// output to stderr so debug logging never corrupts the Go <-> Node wire protocol.
const origStdoutWrite = process.stdout.write.bind(process.stdout);
process.stdout.write = process.stderr.write.bind(process.stderr);
console.log = (...args) => console.error(...args);

function sendFrame(frame) {
  origStdoutWrite(JSON.stringify(frame) + '\n');
}

const srtModuleUrl = process.argv[2];
const workerMode = process.argv[3] === 'public' ? 'public' : 'strict';

if (!srtModuleUrl) {
  sendFrame({ type: 'ready', ok: false, error: 'missing srt module URL argument' });
  process.exit(2);
}

const PRIVATE_RESOLVED_CIDRS = [
  '10.0.0.0/8',
  '172.16.0.0/12',
  '192.168.0.0/16',
  '100.64.0.0/10',
  '198.18.0.0/15',
  'fc00::/7',
];

const BLOCKED_HOST_PATTERNS = [
  'localhost',
  '*.localhost',
  '*.local',
  '*.internal',
  '*.lan',
  '*.home.arpa',
  '*.ts.net',
];

function stripBrackets(host) {
  if (host.startsWith('[') && host.endsWith(']')) {
    return host.slice(1, -1);
  }
  return host;
}

function isBlockedHostname(rawHost) {
  const h = stripBrackets(String(rawHost || '').trim().toLowerCase()).replace(/\.$/, '');
  if (!h || net.isIP(h) !== 0) {
    return 'raw IP literals are blocked; use a public domain name';
  }
  if (!h.includes('.')) {
    return 'single-label internal hostnames are blocked';
  }
  for (const suffix of ['localhost', '.localhost', '.local', '.internal', '.lan', '.home.arpa', '.ts.net']) {
    if (h === suffix || h.endsWith(suffix)) {
      return `internal/overlay domain (${suffix}) is blocked`;
    }
  }
  return null;
}

function publicEgressCallback({ host, port }) {
  const hostReason = isBlockedHostname(host);
  if (hostReason) {
    return { allow: false, reason: hostReason };
  }
  const p = Number(port);
  if (p !== 80 && p !== 443 && p !== 22) {
    return { allow: false, reason: `outbound port ${p} is not permitted (allowed: 80, 443, 22)` };
  }
  return true;
}

function defaultHomeDenyPaths() {
  const home = os.homedir();
  if (!home) return [];
  return [
    path.join(home, '.ssh'),
    path.join(home, '.aws'),
    path.join(home, '.gnupg'),
    path.join(home, '.kube'),
    path.join(home, '.docker'),
    path.join(home, '.config', 'gcloud'),
    path.join(home, '.config', 'gh'),
    path.join(home, '.netrc'),
    path.join(home, '.npmrc'),
    path.join(home, '.pypirc'),
    path.join(home, '.claude'),
    path.join(home, '.gemini'),
    path.join(home, '.bash_history'),
    path.join(home, '.zsh_history'),
    path.join(home, '.srt-settings.json'),
  ];
}

function toLiteralEntries(paths) {
  const seen = new Set();
  const out = [];
  for (const raw of paths || []) {
    const p = typeof raw === 'string' ? raw.trim() : '';
    if (!p || p === '/' || seen.has(p)) continue;
    seen.add(p);
    out.push({ path: p, literal: true });
  }
  return out;
}

function buildCleanChildEnv(envList) {
  const env = {};
  for (const entry of envList || []) {
    if (typeof entry !== 'string') continue;
    const eq = entry.indexOf('=');
    if (eq <= 0) continue;
    const key = entry.slice(0, eq);
    const up = key.toUpperCase();
    // Let SRT's own authenticated proxy wrapper export HTTP_PROXY / HTTPS_PROXY / ALL_PROXY.
    if (up === 'HTTP_PROXY' || up === 'HTTPS_PROXY' || up === 'ALL_PROXY' || up === 'NO_PROXY') {
      continue;
    }
    env[key] = entry.slice(eq + 1);
  }
  return env;
}

function killProcessGroup(child) {
  if (!child || !child.pid) return;
  try {
    process.kill(-child.pid, 'SIGKILL');
  } catch {
    try {
      child.kill('SIGKILL');
    } catch {
      // already exited
    }
  }
}

const activeChildren = new Map();

async function boot() {
  let SandboxManager;
  try {
    const mod = await import(srtModuleUrl);
    SandboxManager = mod.SandboxManager;
    if (!SandboxManager) {
      throw new Error('SandboxManager export missing from @anthropic-ai/sandbox-runtime');
    }
  } catch (err) {
    sendFrame({
      type: 'ready',
      ok: false,
      error: `load @anthropic-ai/sandbox-runtime failed: ${err instanceof Error ? err.message : String(err)}`,
    });
    process.exit(1);
  }

  const inContainer =
    process.platform === 'linux' &&
    (fs.existsSync('/.dockerenv') || fs.existsSync('/run/.containerenv'));
  const weakerNested =
    process.env.AGENT_LITE_SRT_WEAKER_NESTED === '1' ||
    (inContainer && process.env.AGENT_LITE_SRT_WEAKER_NESTED !== '0');

  const baseConfig = {
    network: {
      allowedDomains: [],
      deniedDomains: BLOCKED_HOST_PATTERNS,
      deniedResolvedAddresses: PRIVATE_RESOLVED_CIDRS,
      allowAllUnixSockets: false,
      allowLocalBinding: false,
    },
    filesystem: {
      denyRead: [],
      allowRead: [],
      allowWrite: [],
      denyWrite: [],
    },
    ...(weakerNested ? { enableWeakerNestedSandbox: true } : {}),
  };

  let deps;
  try {
    deps = await SandboxManager.checkDependenciesAsync();
    if (deps.errors && deps.errors.length > 0) {
      sendFrame({
        type: 'ready',
        ok: false,
        error: `missing sandbox dependencies: ${deps.errors.join('; ')}`,
        warnings: deps.warnings || [],
      });
      process.exit(1);
    }
    const askCb = workerMode === 'public' ? publicEgressCallback : undefined;
    await SandboxManager.initialize(baseConfig, askCb, false);
    const netReady = await SandboxManager.waitForNetworkInitialization();
    if (!netReady) {
      throw new Error('SandboxManager network proxy bridge failed to initialize');
    }
  } catch (err) {
    sendFrame({
      type: 'ready',
      ok: false,
      error: err instanceof Error ? err.message : String(err),
    });
    process.exit(1);
  }

  sendFrame({
    type: 'ready',
    ok: true,
    mode: workerMode,
    platform: process.platform,
    proxyPort: SandboxManager.getProxyPort() || 0,
    socksPort: SandboxManager.getSocksProxyPort() || 0,
    linuxHttpSocket: SandboxManager.getLinuxHttpSocketPath() || '',
    warnings: deps?.warnings || [],
  });

  async function handleExec(req) {
    const id = req.id;
    const commandId = randomBytes(16).toString('base64url'); // 22 chars (128-bit)
    const bashBin = req.bashBin || '/bin/bash';
    const maxBytes = Number(req.maxBytes) > 0 ? Number(req.maxBytes) : 540672;
    const timeoutMs = Number(req.timeoutMs) > 0 ? Number(req.timeoutMs) : 300000;

    const rw = Array.isArray(req.readWrite) ? req.readWrite : [];
    const ro = Array.isArray(req.readOnly) ? req.readOnly : [];
    const denied = Array.isArray(req.denied) ? req.denied : [];
    const deniedGlobs = Array.isArray(req.deniedGlobs) ? req.deniedGlobs.filter(Boolean) : [];
    const existingDeniedForWrite = denied.filter((p) => {
      try {
        fs.lstatSync(p);
        return true;
      } catch {
        return false;
      }
    });

    const customConfig = {
      network: {
        allowedDomains: [],
      },
      filesystem: {
        denyRead: [
          ...toLiteralEntries([...denied, ...defaultHomeDenyPaths()]),
          ...deniedGlobs,
        ],
        allowRead: toLiteralEntries([...rw, ...ro]),
        allowWrite: toLiteralEntries(rw),
        denyWrite: toLiteralEntries(existingDeniedForWrite),
      },
      git: {
        safeDirectories: [...rw, ...ro].filter(Boolean),
      },
    };

    let registeredNet = false;
    try {
      if (
        workerMode === 'strict' &&
        !req.disableNetwork &&
        Array.isArray(req.allowedDomains) &&
        req.allowedDomains.length > 0
      ) {
        SandboxManager.registerCommandNetworkLists(commandId, {
          allowedDomains: req.allowedDomains,
        });
        registeredNet = true;
      }

      const wrapped = await SandboxManager.wrapWithSandbox(
        req.command,
        bashBin,
        customConfig,
        undefined,
        { commandId, commandText: req.command }
      );

      const childEnv = buildCleanChildEnv(req.env);
      const result = await new Promise((resolve) => {
        let settled = false;
        let timedOut = false;
        let totalBytes = 0;
        const outChunks = [];

        let child;
        try {
          child = spawn(bashBin, ['--noprofile', '--norc', '-c', wrapped], {
            cwd: req.cwd || process.cwd(),
            env: childEnv,
            detached: true,
            stdio: ['ignore', 'pipe', 'pipe'],
          });
        } catch (spawnErr) {
          resolve({
            output: '',
            exitCode: -1,
            timedOut: false,
            error: spawnErr instanceof Error ? spawnErr.message : String(spawnErr),
          });
          return;
        }

        activeChildren.set(id, child);
        const timer = setTimeout(() => {
          timedOut = true;
          killProcessGroup(child);
        }, timeoutMs);

        const pushChunk = (chunk) => {
          if (totalBytes >= maxBytes) return;
          const rem = maxBytes - totalBytes;
          const slice = chunk.length > rem ? chunk.subarray(0, rem) : chunk;
          outChunks.push(slice);
          totalBytes += slice.length;
        };

        child.stdout?.on('data', pushChunk);
        child.stderr?.on('data', pushChunk);

        const finish = (code, errMsg) => {
          if (settled) return;
          settled = true;
          clearTimeout(timer);
          activeChildren.delete(id);
          resolve({
            output: Buffer.concat(outChunks).toString('utf8'),
            exitCode: typeof code === 'number' ? code : -1,
            timedOut,
            error: errMsg || '',
          });
        };

        child.on('error', (err) => {
          finish(-1, err instanceof Error ? err.message : String(err));
        });
        child.on('close', (code, signal) => {
          if (code === null && signal) {
            finish(137, timedOut ? '' : `killed by ${signal}`);
          } else {
            finish(code ?? 0, '');
          }
        });
      });

      let finalOutput = result.output;
      try {
        finalOutput = SandboxManager.annotateStderrWithSandboxFailures(commandId, finalOutput);
      } catch {
        // non-fatal annotation error
      }

      sendFrame({
        id,
        type: 'result',
        ok: true,
        output: finalOutput,
        exitCode: result.exitCode,
        timedOut: result.timedOut,
        error: result.error || undefined,
      });
    } catch (err) {
      sendFrame({
        id,
        type: 'result',
        ok: false,
        output: '',
        exitCode: -1,
        error: err instanceof Error ? err.message : String(err),
      });
    } finally {
      if (registeredNet) {
        try {
          SandboxManager.unregisterCommandNetworkLists(commandId);
        } catch {
          // ignore
        }
      }
      try {
        SandboxManager.cleanupAfterCommand();
      } catch {
        // ignore
      }
    }
  }

  const rl = readline.createInterface({
    input: process.stdin,
    crlfDelay: Infinity,
  });

  rl.on('line', (line) => {
    const trimmed = line.trim();
    if (!trimmed) return;
    let msg;
    try {
      msg = JSON.parse(trimmed);
    } catch {
      return;
    }
    if (msg.type === 'ping') {
      sendFrame({ id: msg.id, type: 'pong', ok: true });
      return;
    }
    if (msg.type === 'cancel') {
      const child = activeChildren.get(msg.targetId);
      if (child) killProcessGroup(child);
      return;
    }
    if (msg.type === 'shutdown') {
      for (const child of activeChildren.values()) {
        killProcessGroup(child);
      }
      SandboxManager.reset()
        .catch(() => {})
        .finally(() => {
          sendFrame({ id: msg.id, type: 'shutdown', ok: true });
          process.exit(0);
        });
      return;
    }
    if (msg.type === 'exec') {
      void handleExec(msg);
    }
  });

  rl.on('close', () => {
    for (const child of activeChildren.values()) {
      killProcessGroup(child);
    }
    SandboxManager.reset()
      .catch(() => {})
      .finally(() => process.exit(0));
  });
}

boot();
