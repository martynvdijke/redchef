import { test as base, type Page, type APIRequestContext, type BrowserContext } from '@playwright/test';
import { execSync, spawn, type ChildProcess } from 'child_process';
import path from 'path';
import fs from 'fs';
import http from 'http';
import net from 'net';

const ROOT = path.resolve(__dirname, '..');
const BINARY = '/tmp/redchef-e2e';

export interface ServerInstance {
  process: ChildProcess;
  url: string;
  stop: () => void;
}

/**
 * Build the Go binary. Always rebuilds so the suite never runs against a
 * stale binary after source changes.
 */
export function ensureBinary(): void {
  // Build only the main package (module root) — `./...` matches multiple
  // packages and would require -o to be a directory.
  execSync('go build -o ' + BINARY + ' .', { cwd: ROOT, stdio: 'pipe' });
}

/**
 * Start the RedChef server on a random available port.
 * Returns the server instance with url and stop function.
 */
function getFreePort(): Promise<number> {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.unref();
    srv.on('error', reject);
    srv.listen(0, '127.0.0.1', () => {
      const address = srv.address();
      const port = typeof address === 'object' && address ? address.port : 0;
      srv.close(() => resolve(port));
    });
  });
}

function removeState(dbPath: string, uploadDir: string): void {
  for (const f of [dbPath, dbPath + '-wal', dbPath + '-shm']) {
    try { fs.unlinkSync(f); } catch { /* ok */ }
  }
  try { fs.rmSync(uploadDir, { recursive: true, force: true }); } catch { /* ok */ }
}

export async function startServer(): Promise<ServerInstance> {
  ensureBinary();

  const dbPath = '/tmp/redchef-e2e.db';
  const uploadDir = '/tmp/redchef-e2e-media';

  // Clean up any previous state
  removeState(dbPath, uploadDir);
  try { fs.mkdirSync(uploadDir, { recursive: true }); } catch { /* ok */ }

  const port = await getFreePort();

  const proc = spawn(BINARY, [], {
    cwd: ROOT,
    stdio: ['ignore', 'pipe', 'pipe'],
    env: {
      ...process.env,
      PORT: String(port),
      DB_PATH: dbPath,
      UPLOAD_DIR: uploadDir,
    },
  });

  // Capture server output so a startup failure reports the real cause
  // instead of a generic "server not reachable" timeout.
  let output = '';
  const capture = (chunk: Buffer) => {
    output = (output + chunk.toString()).slice(-8192);
  };
  proc.stdout?.on('data', capture);
  proc.stderr?.on('data', capture);

  let exited = false;
  let exitInfo = '';
  const exitPromise = new Promise<void>((resolve) => {
    proc.once('exit', (code, signal) => {
      exited = true;
      exitInfo = `exit code ${code ?? 'null'}${signal ? `, signal ${signal}` : ''}`;
      resolve();
    });
    proc.once('error', (err) => {
      exited = true;
      exitInfo = `spawn error: ${err.message}`;
      resolve();
    });
  });

  const url = `http://localhost:${port}`;

  let stopped = false;
  const stop = () => {
    if (stopped) return;
    stopped = true;
    if (!exited) {
      proc.kill('SIGTERM');
      const force = setTimeout(() => {
        if (!exited) proc.kill('SIGKILL');
      }, 3000);
      force.unref();
    }
    proc.once('exit', () => removeState(dbPath, uploadDir));
    if (exited) removeState(dbPath, uploadDir);
  };

  try {
    // Wait for server to be ready; fail fast if the process exits (e.g. a
    // ServeMux route conflict panic) and show its output.
    await waitForServer(url, 20000, () => ({ exited, exitInfo, output }), exitPromise);
  } catch (err) {
    stop();
    const detail = output ? `\n--- server output ---\n${output.trim()}` : '';
    throw new Error(`${err instanceof Error ? err.message : String(err)}${detail}`);
  }

  return { process: proc, url, stop };
}

function waitForServer(
  url: string,
  timeoutMs: number,
  state: () => { exited: boolean; exitInfo: string; output: string },
  exitPromise: Promise<void>,
): Promise<void> {
  const start = Date.now();
  return new Promise((resolve, reject) => {
    let settled = false;
    const finish = (err?: Error) => {
      if (settled) return;
      settled = true;
      clearTimeout(deadline);
      if (err) reject(err); else resolve();
    };

    const deadline = setTimeout(
      () => finish(new Error(`Server not ready after ${timeoutMs}ms`)),
      timeoutMs,
    );
    deadline.unref();

    exitPromise.then(() => {
      const s = state();
      finish(new Error(`Server exited before becoming ready (${s.exitInfo})`));
    });

    function poll() {
      if (settled) return;
      const s = state();
      if (s.exited) {
        finish(new Error(`Server exited before becoming ready (${s.exitInfo})`));
        return;
      }
      const req = http.get(url + '/api/settings/analytics', (res) => {
        res.resume();
        if (res.statusCode === 200) {
          finish();
        } else if (Date.now() - start > timeoutMs) {
          finish(new Error(`Server not ready after ${timeoutMs}ms (status ${res.statusCode})`));
        } else {
          setTimeout(poll, 200);
        }
      });
      req.on('error', () => {
        if (settled) return;
        if (Date.now() - start > timeoutMs) {
          finish(new Error(`Server not reachable after ${timeoutMs}ms`));
        } else {
          setTimeout(poll, 200);
        }
      });
      req.setTimeout(2000, () => req.destroy());
      req.end();
    }
    poll();
  });
}

/**
 * Create a new user via the API and return the session cookie.
 * Also returns the full APIRequestContext with the cookie set.
 */
export async function registerAndLogin(
  request: APIRequestContext,
  baseURL: string,
  email: string,
  password: string,
): Promise<{ cookies: { name: string; value: string }[] }> {
  // Register
  const regRes = await request.post(`${baseURL}/api/auth/register`, {
    data: { email, password },
  });
  if (regRes.status() !== 201 && regRes.status() !== 409) {
    // 409 means already exists, that's ok for shared-state tests
    throw new Error(`Register failed: ${regRes.status()} ${await regRes.text()}`);
  }

  // Login (with retry for SQLite WAL write-read race)
  let loginRes = await request.post(`${baseURL}/api/auth/login`, {
    data: { email, password },
  });
  if (loginRes.status() !== 200) {
    // Short delay to let WAL checkpoint propagate
    await new Promise(r => setTimeout(r, 100));
    loginRes = await request.post(`${baseURL}/api/auth/login`, {
      data: { email, password },
    });
  }
  if (loginRes.status() !== 200) {
    throw new Error(`Login failed: ${loginRes.status()} ${await loginRes.text()}`);
  }

  const cookies = loginRes.headers()['set-cookie'];
  if (!cookies) {
    // Extract from headers array
    const allHeaders = loginRes.headersArray();
    const cookieHeaders = allHeaders.filter(h => h.name.toLowerCase() === 'set-cookie');
    const sessionCookies = cookieHeaders.map(h => {
      const parts = h.value.split(';')[0]; // session_token=xxx
      const [name, ...valParts] = parts.split('=');
      return { name, value: valParts.join('=') };
    });
    return { cookies: sessionCookies };
  }

  const parts = cookies.split(';')[0];
  const [name, ...valParts] = parts.split('=');
  return { cookies: [{ name, value: valParts.join('=') }] };
}

/**
 * Create an API token for the given session and return the raw secret.
 * Mutation endpoints (/api/pay/*, comments, favourites, tips) require a
 * bearer API token in addition to the session cookie.
 */
export async function createApiToken(
  request: APIRequestContext,
  baseURL: string,
  cookies: { name: string; value: string }[],
  name = 'e2e',
): Promise<string> {
  const res = await request.post(`${baseURL}/api/tokens`, {
    data: { name },
    headers: { Cookie: `${cookies[0].name}=${cookies[0].value}` },
  });
  if (res.status() !== 201) {
    throw new Error(`Token creation failed: ${res.status()} ${await res.text()}`);
  }
  const body = await res.json();
  return body.token as string;
}
