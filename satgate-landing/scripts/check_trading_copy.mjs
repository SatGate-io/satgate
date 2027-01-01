import assert from 'node:assert/strict';
import { chromium } from 'playwright';

// Run against the locally built site, like check_csp.mjs.
const origin = process.env.CSP_TEST_ORIGIN || 'http://127.0.0.1:3114';
assert.equal(new URL(origin).origin, origin, 'expected an origin with no path or credentials');
assert.equal(new URL(origin).hostname, '127.0.0.1', 'local verification only');
const signup = 'https://cloud.satgate.io/cloud/signup';
const personalSignup = `${signup}?intent=trading`;
const connectLabel = 'Connect with your own API key (Free)';
const live = 'Live today (BYOK): Connect your own Alpaca or Kalshi API keys in minutes (stocks, crypto, and prediction markets — paper or live).';
const early = 'Early access: Robinhood connections are running on our own accounts while we complete partner review. Join the Robinhood waitlist →';
const staleClaim = /waiting on approval|pending approval|when they open|Join the early-access list/i;
const title = 'Dollar limits and signed receipts for AI trading agents | SatGate';
const description = 'Dollar limits for your AI trading agent. Approve large orders, give each agent its own key, get signed receipts, and stop any agent with one button.';
const browser = await chromium.launch({ headless: true });
try {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, serviceWorkers: 'block' });
  await context.route('**/*', route => {
    const request = route.request();
    return new URL(request.url()).origin === origin && request.method() === 'GET'
      ? route.continue() : route.abort();
  });
  const page = await context.newPage();
  assert.equal((await page.goto(`${origin}/trading`)).status(), 200);

  // K1–K3 and the revised Robinhood introduction.
  assert.equal(await page.getByRole('heading', { level: 1 }).innerText(),
    'One budget for your AI agent, across Alpaca, Kalshi, and Robinhood.');
  for (const copy of [
    'Set a dollar limit once. SatGate stops the agent at that limit wherever it trades, and signs a receipt for every order.',
    'SatGate is built for Robinhood first. Everything in this section is about Robinhood.',
  ]) {
    assert.ok(await page.getByText(copy, { exact: true }).isVisible(), copy);
  }
  for (const line of [live, early]) assert.ok(await page.locator('p').filter({ hasText: line }).isVisible(), line);
  assert.doesNotMatch(await page.locator('body').innerText(), staleClaim);
  assert.doesNotMatch(await page.locator('body').innerText(), /works with today|set up my agent's limits/i);
  assert.doesNotMatch(await page.locator('body').innerText(), /connect agents from the AI apps you already use and give each its own limits\./i);

  // The three main CTAs, without following off-site links.
  const links = page.getByRole('link', { name: connectLabel, exact: true });
  assert.equal(await links.count(), 3);
  assert.deepEqual(await links.evaluateAll(anchors => anchors.map(link => link.getAttribute('href'))),
    Array(3).fill(personalSignup));
  for (const link of await links.all()) {
    assert.ok(await link.isVisible());
    assert.equal((await link.innerText()).trim(), connectLabel);
  }
  // The desktop menu: one visible sign-up link, to the trading sign-up.
  const menuSignup = page.getByRole('navigation').getByRole('link', { name: 'Start free trial', exact: true });
  assert.equal(await menuSignup.count(), 1);
  assert.ok(await menuSignup.isVisible());
  assert.equal(await menuSignup.getAttribute('href'), personalSignup);
  assert.equal(await page.locator(`a[href="${signup}"]`).count(), 0);
  assert.equal(await page.getByText('Free for personal use. No card needed.', { exact: true }).count(), 2);

  assert.equal(await page.title(), title);
  assert.equal(await page.locator('meta[name="description"]').getAttribute('content'), description);
  assert.equal(await page.locator('meta[property="og:title"]').getAttribute('content'), title);
  assert.equal(await page.locator('meta[property="og:description"]').getAttribute('content'), description);
  assert.equal(await page.locator('link[rel="canonical"]').getAttribute('href'), 'https://satgate.io/trading');
  assert.equal(await page.getByRole('link', { name: 'Powered by the SatGate economic firewall.', exact: true }).getAttribute('href'), '/');

  await page.setViewportSize({ width: 390, height: 900 });
  const menu = page.getByRole('navigation');
  const toggle = menu.getByRole('button', { name: 'Toggle menu' });
  await toggle.click();
  assert.equal(await toggle.getAttribute('aria-expanded'), 'true');
  assert.equal(await menu.getByRole('link', { name: 'Start free trial', exact: true }).getAttribute('href'), personalSignup);
  await page.setViewportSize({ width: 1440, height: 900 });

  assert.equal((await page.goto(`${origin}/pricing`)).status(), 200);
  const personalLink = page.getByRole('link', { name: connectLabel, exact: true });
  assert.equal(await personalLink.count(), 1);
  assert.equal(await personalLink.getAttribute('href'), personalSignup);
  assert.equal(await page.getByRole('link', { name: 'See which brokerages work', exact: true }).getAttribute('href'), '/trading');
  assert.equal(await page.getByRole('navigation').getByRole('link', { name: 'Start free trial', exact: true }).getAttribute('href'), signup);

  // The homepage: the approved lines, and nothing that says Kalshi is still closed.
  assert.equal((await page.goto(`${origin}/`)).status(), 200);
  assert.equal(await page.getByRole('heading', { level: 1 }).innerText(), 'Give your AI agent controlled access to your real brokerage accounts.');
  for (const line of [live, early]) assert.ok(await page.locator('p').filter({ hasText: line }).isVisible(), line);
  assert.ok(await page.getByText('SatGate is not affiliated with or endorsed by Alpaca, Kalshi, or Robinhood.', { exact: true }).isVisible());
  assert.ok(await page.getByText('Pick a dollar amount. Any order above it that fits your limits waits for your yes, by email or in SatGate.', { exact: true }).isVisible());
  assert.doesNotMatch(await page.locator('body').innerText(), staleClaim);
  for (const link of await page.getByRole('link', { name: connectLabel, exact: true }).all()) assert.equal(await link.getAttribute('href'), personalSignup);

  // K5 and the platform's unchanged links.
  assert.equal((await page.goto(`${origin}/gateway`)).status(), 200);
  assert.doesNotMatch(await page.locator('body').innerText(), staleClaim);
  const platformCopy = page.locator('p').filter({ hasText: 'Give your AI agent controlled access to your real brokerage accounts.' });
  assert.ok(await platformCopy.isVisible());
  assert.equal(await platformCopy.getByRole('link', { name: 'See how', exact: true }).getAttribute('href'), '/trading');
  const trialLinks = page.getByRole('link', { name: 'Start free trial', exact: true });
  assert.ok(await trialLinks.count());
  for (const link of await trialLinks.all()) assert.equal(await link.getAttribute('href'), signup);
  assert.doesNotMatch(await page.locator('body').innerText(), /set up my agent's limits/i, '/gateway: old trading CTA');

  assert.equal((await page.goto(`${origin}/sandbox`)).status(), 200);
  assert.doesNotMatch(await page.locator('body').innerText(), /set up my agent's limits/i, '/sandbox: old trading CTA');

  const redirect = await context.request.get(`${origin}/platform`, { maxRedirects: 0 });
  assert.equal(redirect.status(), 307);
  assert.equal(redirect.headers().location, '/gateway');
  console.log('PASS homepage and trading copy, sign-up links, unchanged metadata and trial copy, and /platform redirect');
} finally {
  await browser.close();
}
