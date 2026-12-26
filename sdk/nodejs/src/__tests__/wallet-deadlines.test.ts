import { getEventListeners } from 'node:events';
import { AlbyWallet, LNDWallet, SatGateAgentClient } from '../agent-client';
import { PaymentFailedError } from '../errors';

function finishLater(signal: AbortSignal | null | undefined, response: Response, stallBody: boolean) {
  if (stallBody) {
    const read = response.json.bind(response);
    return Promise.resolve(Object.assign(response, {
      json: async () => {
        await finishLater(signal, response, false);
        return read();
      },
    }));
  }
  return new Promise<Response>((resolve, reject) => {
    const onAbort = () => {
      clearTimeout(timer);
      reject(signal?.reason);
    };
    const timer = setTimeout(() => {
      signal?.removeEventListener('abort', onAbort);
      resolve(response);
    }, 150);
    signal?.addEventListener('abort', onAbort, { once: true });
  });
}

const challenge = () => new Response('{"invoice":"sample","macaroon":"proof"}', {
  status: 402, headers: { 'Content-Type': 'application/json' },
});

function client(wallet: { payInvoice: (invoice: string) => Promise<string>; getBalance: () => Promise<number> }) {
  return new SatGateAgentClient({ gatewayUrl: 'http://127.0.0.1', token: 'example', wallet, timeout: 20 });
}

afterEach(() => jest.restoreAllMocks());

it.each([
  ['LND', false], ['Alby', false], ['LND', true], ['Alby', true],
])('bounds a %s payment with the client deadline (body: %s)', async (kind, stallBody) => {
  const wallet = kind === 'LND'
    ? new LNDWallet({ host: '127.0.0.1', macaroonHex: '01' })
    : new AlbyWallet({ accessToken: 'example' });
  const fetch = jest.spyOn(globalThis, 'fetch')
    .mockImplementation(() => { throw new Error('unexpected request'); })
    .mockResolvedValueOnce(challenge())
    .mockImplementationOnce((_url, init) => finishLater(init?.signal, new Response('{"payment_preimage":"paid"}'), stallBody));

  await expect(client(wallet).get('/sample')).rejects.toMatchObject({
    name: 'PaymentTimeoutError', message: 'Payment timed out; result unknown',
  });
  expect(fetch).toHaveBeenCalledTimes(2);
  expect(fetch.mock.calls[1][1]?.signal?.aborted).toBe(true);
});

it('bounds a custom payment without making another attempt', async () => {
  const payInvoice = jest.fn(async () => {
    await finishLater(undefined, new Response(null), false);
    return 'paid';
  });
  const fetch = jest.spyOn(globalThis, 'fetch')
    .mockImplementation(() => { throw new Error('unexpected request'); })
    .mockResolvedValueOnce(challenge());
  await expect(client({ payInvoice, getBalance: async () => 0 }).get('/sample')).rejects.toMatchObject({
    name: 'PaymentTimeoutError',
  });
  await payInvoice.mock.results[0].value;
  expect(payInvoice).toHaveBeenCalledTimes(1);
  expect(fetch).toHaveBeenCalledTimes(1);
});

it('keeps a refused payment distinct from a timeout', async () => {
  jest.spyOn(globalThis, 'fetch').mockImplementation(() => { throw new Error('unexpected request'); })
    .mockResolvedValueOnce(challenge()).mockResolvedValueOnce(new Response('declined', { status: 400 }));
  const wallet = new AlbyWallet({ accessToken: 'example' });
  await expect(client(wallet).get('/sample')).rejects.toBeInstanceOf(PaymentFailedError);
});

describe('paid request', () => {
  beforeEach(() => jest.useFakeTimers());
  afterEach(() => jest.useRealTimers());

  function start(stallBody: boolean, signal?: AbortSignal) {
    const payInvoice = jest.fn(async () => 'paid');
    const fetch = jest.spyOn(globalThis, 'fetch')
      .mockImplementation(() => { throw new Error('unexpected request'); })
      .mockResolvedValueOnce(challenge())
      .mockImplementationOnce((_url, init) => finishLater(init?.signal, new Response('{"answer":"complete"}'), stallBody));
    const result = client({ payInvoice, getBalance: async () => 0 }).get('/sample', { signal })
      .catch((error: unknown) => error);
    return { result, payInvoice, fetch };
  }

  it('times out waiting for headers without paying again', async () => {
    const caller = new AbortController();
    const { result, payInvoice, fetch } = start(false, caller.signal);
    await jest.advanceTimersByTimeAsync(150);
    expect(await result).toMatchObject({ message: 'Paid request timed out' });
    expect(payInvoice).toHaveBeenCalledTimes(1);
    expect(fetch).toHaveBeenCalledTimes(2);
    expect(fetch.mock.calls[1][1]?.signal?.aborted).toBe(true);
    expect(getEventListeners(caller.signal, 'abort')).toHaveLength(0);
  });

  it('reads a slow body after quick headers past the deadline', async () => {
    const caller = new AbortController();
    const { result, fetch } = start(true, caller.signal);
    await jest.advanceTimersByTimeAsync(150);
    expect(await result).toMatchObject({ statusCode: 200, data: { answer: 'complete' } });
    expect(fetch.mock.calls[1][1]?.signal?.aborted).toBe(false);
    expect(getEventListeners(caller.signal, 'abort')).toHaveLength(0);
  });

  it('does not send the paid request with an already aborted signal', async () => {
    const caller = new AbortController();
    const reason = new Error('Cancelled by caller');
    caller.abort(reason);
    const { result, fetch } = start(false, caller.signal);
    await jest.advanceTimersByTimeAsync(150);
    expect(await result).toBe(reason);
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(getEventListeners(caller.signal, 'abort')).toHaveLength(0);
  });

  it.each([['before', false], ['after', true]] as const)(
    'honors the caller signal %s headers', async (_phase, stallBody) => {
      const caller = new AbortController();
      const { result, fetch } = start(stallBody, caller.signal);
      await jest.advanceTimersByTimeAsync(stallBody ? 21 : 0);
      expect(fetch).toHaveBeenCalledTimes(2);
      const reason = new Error('Cancelled by caller');
      caller.abort(reason);
      await jest.advanceTimersByTimeAsync(0);
      expect(jest.getTimerCount()).toBe(0);
      expect(await result).toBe(reason);
      expect(getEventListeners(caller.signal, 'abort')).toHaveLength(0);
    },
  );
});

it.each([new LNDWallet({ macaroonHex: '01' }), new AlbyWallet({ accessToken: 'example' })])(
  'bounds the standalone wallet balance request (%#)', async (wallet) => {
    jest.useFakeTimers();
    try {
      const fetch = jest.spyOn(globalThis, 'fetch').mockImplementation((_url, init) => {
        expect(init?.signal).toBeDefined();
        return new Promise((_resolve, reject) => {
          init?.signal?.addEventListener('abort', () => reject(init.signal?.reason), { once: true });
        });
      });
      const result = expect(wallet.getBalance()).rejects.toThrow('Wallet request timed out');
      await jest.advanceTimersByTimeAsync(30_000);
      await result;
      expect(fetch.mock.calls[0][1]?.signal?.aborted).toBe(true);
    } finally {
      jest.useRealTimers();
    }
  },
);
