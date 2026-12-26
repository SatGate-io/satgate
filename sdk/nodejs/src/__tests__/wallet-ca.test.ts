import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { createServer, Server } from 'node:https';
import { AddressInfo } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import { LNDWallet } from '../agent-client';

let dir: string;
let ca: string;
let server: Server;
let wrongName: Server;

async function serve(name: string, san: string): Promise<Server> {
  const key = join(dir, `${name}.key`);
  const cert = join(dir, `${name}.pem`);
  execFileSync('openssl', ['req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:prime256v1',
    '-nodes', '-days', '1', '-subj', `/CN=${name}`, '-addext', `subjectAltName=${san}`,
    '-keyout', key, '-out', cert], { stdio: 'ignore' });
  const server = createServer({ key: readFileSync(key), cert: readFileSync(cert) }, (req, res) => {
    req.resume();
    if (req.headers['grpc-metadata-macaroon'] !== '01') {
      res.writeHead(401).end();
      return;
    }
    if (req.url === '/redirect/v1/balance/channels') {
      res.writeHead(302, { Location: '/v1/balance/channels' }).end();
      return;
    }
    res.writeHead(200, { 'Content-Type': 'application/json' }).end('{"balance":"42","payment_preimage":"abc"}');
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  return server;
}

beforeAll(async () => {
  dir = mkdtempSync(join(tmpdir(), 'wallet-ca-'));
  ca = join(dir, 'origin.pem');
  server = await serve('origin', 'IP:127.0.0.1');
  wrongName = await serve('other', 'DNS:other.invalid');
});

afterAll(async () => {
  for (const s of [server, wrongName]) {
    if (s) {
      s.closeAllConnections();
      await new Promise<void>((resolve) => s.close(() => resolve()));
    }
  }
  rmSync(dir, { recursive: true, force: true });
});

const host = (s: Server) => `127.0.0.1:${(s.address() as AddressInfo).port}`;

it('trusts the configured certificate only for this wallet', async () => {
  const wallet = new LNDWallet({ host: host(server), macaroonHex: '01', certPath: ca });
  await expect(wallet.getBalance()).resolves.toBe(42);
  await expect(wallet.payInvoice('sample')).resolves.toBe('abc');
  await expect(new LNDWallet({ host: host(server), macaroonHex: '01' }).getBalance()).rejects.toThrow();
  await expect(globalThis.fetch(`https://${host(server)}/`)).rejects.toThrow();
});

it('keeps hostname verification enabled', async () => {
  const wallet = new LNDWallet({ host: host(wrongName), macaroonHex: '01', certPath: join(dir, 'other.pem') });
  await expect(wallet.getBalance()).rejects.toThrow();
});

it('refuses redirects with a configured certificate', async () => {
  const wallet = new LNDWallet({ host: `${host(server)}/redirect`, macaroonHex: '01', certPath: ca });
  await expect(wallet.getBalance()).rejects.toMatchObject({ name: 'RedirectRefusedError', statusCode: 302 });
});

it('reports an unreadable certificate', () => {
  expect(() => new LNDWallet({ macaroonHex: '01', certPath: join(dir, 'missing.pem') }))
    .toThrow('Could not read wallet certificate');
});
