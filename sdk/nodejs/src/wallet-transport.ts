import { Agent, request } from 'node:https';
import { Readable } from 'node:stream';

// LND uses string JSON bodies. Native HTTPS sends no Accept-Encoding header
// and accepts an agent without altering trust for global fetch.
export function fetchWithCA(url: string, init: RequestInit, agent: Agent) {
  const headers = Object.fromEntries(new Headers(init.headers).entries());
  const body = typeof init.body === 'string' ? init.body : undefined;
  if (body !== undefined) headers['content-length'] = String(Buffer.byteLength(body));
  return new Promise<Pick<Response, 'ok' | 'status' | 'text' | 'json'> & { body: Readable }>((resolve, reject) => {
    const req = request(url, { method: init.method, headers, agent, signal: init.signal ?? undefined }, (incoming) => {
      const status = incoming.statusCode ?? 0;
      const data = new Response(Readable.toWeb(incoming) as ReadableStream<Uint8Array>);
      resolve({
        status,
        body: incoming,
        ok: status >= 200 && status < 300,
        text: () => data.text(),
        json: () => data.json(),
      });
    });
    req.once('error', reject);
    req.end(body);
  });
}
