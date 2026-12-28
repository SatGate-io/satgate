import assert from 'node:assert/strict';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { chromium } from 'playwright';

// Run against `npm start` after a local production build. Optionally set
// HOME_ABOUT_EVIDENCE_DIR to save evidence and HOME_ABOUT_BASELINE to the
// home-exterior.json captured by the same check against the unchanged build.
const origin = process.env.CSP_TEST_ORIGIN || 'http://127.0.0.1:3114';
assert.equal(new URL(origin).origin, origin, 'expected an origin with no path or credentials');
assert.equal(new URL(origin).hostname, '127.0.0.1', 'local verification only');
const evidence = process.env.HOME_ABOUT_EVIDENCE_DIR;
const baseline = process.env.HOME_ABOUT_BASELINE;
const canonical = 'https://satgate.io/about';
const normalize = text => text.replace(/[\t\n\f\r ]+/g, ' ').replace(/^ | $/g, '');
const renderedText = locator => locator.evaluate(el => window.readRenderedText(el));
const textOf = async locator => normalize(await renderedText(locator));
const heroCopy = [
  'The economic firewall for AI agents',
  'Intelligence without unlimited authority.',
  'Let your agents act on money without handing them your accounts.',
  'Your agents never receive your broker or payment credentials.',
  "Limits are enforced outside the AI, so an agent can't talk its way past them.",
  'Pause or revoke any agent from your phone.',
  'Every governed action gets a signed receipt you can check yourself.',
  'Any agent. Bounded authority. One economic policy.',
];
const aboutCopy = [
  'Intelligence does not confer authority.',
  "Signing in as a person should not give an AI agent that person's authority.",
  'Economic authority must be delegated on purpose, with limits, and revocable.',
  'Enforcement must sit outside the intelligence it governs.',
  'Every economic commitment must be accountable.',
  "We think the future of AI is accountable autonomy: agents free to act inside limits they can't change.",
  'These are our principles.',
];
const oldHeroCopy = [
  'AI within limits',
  'An economic firewall for AI agents.',
  'Any agent. Any platform. Signed receipts anyone can check.',
  'Keep your AI agents within budget on the paid services they use. Make external agents pay before they use yours. SatGate signs a receipt when it refuses an agent over a budget, a missing payment or a tool permission, and when an agent spends from a budget in Control.',
  'Each time an agent uses a service, SatGate checks it first. (Developers call these services APIs.) Your own agents stop when their budget runs out. External agents pay on the routes you choose, so abusing your API gets expensive, and paying never gets them past your access rules.',
];
const heroLinks = [
  ['Start free trial', 'https://cloud.satgate.io/cloud/signup'],
  ['Try the 90-second demo', '/sandbox#golden-path'],
  ['Join the early-access list.', '/trading'],
  ['Build with SatGate', '/build'],
  ['See a signed receipt (Evidence Pack)', '/evidence-pack-demo'],
  ['See how', '/trading'],
  ['Open-source core gateway', 'https://github.com/SatGate-io/satgate'],
  ['See how it works', '/protect'],
];

async function countCopy(page, copy, route) {
  const body = await textOf(page.locator('body'));
  for (const line of copy) {
    const count = body.split(line).length - 1;
    assert.equal(count, 1, `${route}: exact visible count for ${JSON.stringify(line)}`);
    console.log(`${route}: ${count} × ${line}`);
  }
}

async function assertBlocks(blocks, tags, names, label) {
  assert.deepEqual(await blocks.evaluateAll(nodes => nodes.map(node => node.tagName)), tags, `${label}: block tags and order`);
  assert.deepEqual(await Promise.all((await blocks.all()).map(textOf)), names, `${label}: exact block text and order`);
}

async function layout(page, width, targets, list, listStyle) {
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), width, 'no horizontal page overflow');
  for (const locator of targets) {
    assert.ok(await locator.isVisible(), `${locator}: visible at ${width}px`);
    const errors = await locator.evaluate(el => {
      const range = document.createRange();
      range.selectNodeContents(el);
      const lines = Array.from(range.getClientRects()).filter(rect => rect.width && rect.height);
      const errors = [];
      if (!lines.length) errors.push('no rendered content');
      for (const rect of lines) {
        if (rect.left < -1 || rect.right > document.documentElement.clientWidth + 1) errors.push('outside viewport');
        for (let parent = el; parent; parent = parent.parentElement) {
          const style = getComputedStyle(parent);
          const box = parent.getBoundingClientRect();
          if (style.opacity === '0' || style.clipPath !== 'none') errors.push('hidden or clipped');
          if (['hidden', 'clip', 'auto', 'scroll'].includes(style.overflowX) &&
            (rect.left < box.left - 1 || rect.right > box.right + 1)) errors.push('horizontally clipped');
          if (['hidden', 'clip', 'auto', 'scroll'].includes(style.overflowY) &&
            (rect.top < box.top - 1 || rect.bottom > box.bottom + 1)) errors.push('vertically clipped');
        }
      }
      return [...new Set(errors)];
    });
    assert.deepEqual(errors, [], `${locator}: unclipped content at ${width}px`);
  }
  assert.ok(await list.evaluate((el, type) => {
    const left = el.getBoundingClientRect().left;
    return !el.hasAttribute('reversed') && (el.getAttribute('start') ?? '1') === '1' &&
      [...el.children].every(item => {
        const style = getComputedStyle(item);
        const marker = getComputedStyle(item, '::marker');
        return style.display === 'list-item' && style.listStyleType === type &&
          style.listStylePosition === 'outside' && !item.hasAttribute('value') &&
          marker.content === 'normal' && parseFloat(marker.fontSize) > 0 &&
          item.getBoundingClientRect().left - left >= parseFloat(marker.fontSize);
      });
  }, listStyle), `visible native ${listStyle} markers with room at ${width}px`);
  console.log(`${new URL(page.url()).pathname}: ${width}px, no horizontal overflow or clipped copy, markers enabled`);
}

async function homeExterior(page, ctas) {
  // Capture the same rendered view on both builds, excluding only the children
  // before the CTA row and the approved addition beside Why SatGate.
  return ctas.evaluate(row => {
    const omitted = [];
    function hide(el) {
      omitted.push([el, el.getAttribute('style')]);
      el.style.setProperty('display', 'none', 'important');
    }
    for (let el = row.previousElementSibling; el; el = el.previousElementSibling) hide(el);
    const why = document.querySelector('footer a[href="/why"]');
    const nextItem = why?.closest('li')?.nextElementSibling;
    const about = nextItem?.querySelector('a[href="/about"]');
    if (about?.innerText === 'About' && nextItem.innerText === 'About') hide(nextItem);
    try {
      return {
        text: window.readRenderedText(document.body),
        links: [...document.querySelectorAll('a[href]')]
          .filter(link => !omitted.some(([node]) => node.contains(link)))
          .map(link => [link.innerText, link.getAttribute('href')]),
      };
    } finally {
      for (const [el, style] of omitted) {
        if (style === null) el.removeAttribute('style');
        else el.setAttribute('style', style);
      }
    }
  }).then(({ text, links }) => ({ text: normalize(text), links: links.map(([label, href]) => [normalize(label), href]) }));
}

if (evidence) await mkdir(evidence, { recursive: true });
const snapshots = {};
const browser = await chromium.launch({ headless: true });
try {
  const views = [];
  for (const width of [1440, 390]) {
    const context = await browser.newContext({ viewport: { width, height: 900 }, serviceWorkers: 'block' });
    await context.route('**/*', route => {
      const request = route.request();
      return new URL(request.url()).origin === origin && request.method() === 'GET' ? route.continue() : route.abort();
    });
    await context.addInitScript(() => {
      // innerText omits display:none and visibility:hidden, but still includes
      // the closed mobile menu (opacity:0) and visually hidden clipped text.
      window.readRenderedText = root => {
        if (!root.checkVisibility({ opacityProperty: true, visibilityProperty: true })) return '';
        const hidden = [...root.querySelectorAll('*')].filter(el => {
          const style = getComputedStyle(el);
          if (style.opacity === '0' || style.clipPath === 'inset(50%)') return true;
          if (style.clip === 'auto') return false;
          const rect = el.getBoundingClientRect();
          return rect.width <= 1 && rect.height <= 1;
        }).map(el => [el, el.getAttribute('style')]);
        try {
          for (const [el] of hidden) el.style.setProperty('display', 'none', 'important');
          return root.innerText;
        } finally {
          for (const [el, style] of hidden) {
            if (style === null) el.removeAttribute('style');
            else el.setAttribute('style', style);
          }
        }
      };
    });
    const page = await context.newPage();
    assert.equal((await page.goto(`${origin}/`)).status(), 200, '/: HTTP status');
    const hero = page.locator('header').filter({ has: page.locator('h1') });
    const ctas = hero.getByRole('link', { name: 'Start free trial', exact: true }).locator('..');
    snapshots[width] = await homeExterior(page, ctas);
    if (evidence) {
      await writeFile(join(evidence, 'home-exterior.json'), JSON.stringify(snapshots, null, 2) + '\n');
      await writeFile(join(evidence, `home-${width}.txt`), await renderedText(page.locator('body')) + '\n');
      await writeFile(join(evidence, `hero-${width}.txt`), await renderedText(hero) + '\n');
    }
    views.push({ width, context, page, hero, ctas });
  }
  for (const { width, context, page, hero, ctas } of views) {
    await countCopy(page, heroCopy, '/');
    const h1 = page.locator('h1');
    assert.equal(await h1.count(), 1, '/: single H1');
    const beforeCtas = ctas.locator('xpath=preceding-sibling::*');
    await assertBlocks(beforeCtas, ['DIV', 'H1', 'P', 'UL', 'P'],
      [heroCopy[0], heroCopy[1], heroCopy[2], heroCopy.slice(3, 7).join(' '), heroCopy[7]], '/: copy before buttons');
    const copyBeforeCtas = await ctas.evaluate(row => {
      const range = document.createRange();
      range.setStart(row.parentNode, 0);
      range.setEndBefore(row);
      const selection = window.getSelection();
      selection.removeAllRanges();
      selection.addRange(range);
      const text = selection.toString();
      selection.removeAllRanges();
      return text;
    });
    assert.equal(normalize(copyBeforeCtas), heroCopy.join(' '), '/: full rendered copy before buttons');
    const bullets = hero.locator('ul');
    const bulletItems = bullets.locator(':scope > *');
    await assertBlocks(bulletItems, Array(4).fill('LI'), heroCopy.slice(3, 7), '/: four hero bullets');
    const heroText = await textOf(hero);
    for (const line of oldHeroCopy) assert.ok(!heroText.includes(line), `/: retired hero copy: ${line}`);
    console.log('/: all five retired hero strings absent');
    assert.deepEqual(await hero.getByRole('link').evaluateAll(links => links.map(link => [link.innerText, link.getAttribute('href')])), heroLinks, '/: unchanged hero links and order');
    const buttons = ctas.getByRole('link');
    assert.deepEqual(await buttons.allInnerTexts(), heroLinks.slice(0, 2).map(([label]) => label), '/: unchanged button row');
    assert.ok(await hero.getByText('14 days free. No credit card.', { exact: true }).isVisible(), '/: unchanged trial note');
    const video = hero.locator('video');
    assert.ok(await video.isVisible(), '/: visible overview video');
    assert.equal(await video.getAttribute('poster'), '/satgate-overview-poster.jpg');
    assert.equal(await video.getAttribute('preload'), 'none');
    assert.equal(await video.locator('source').getAttribute('src'), '/satgate-overview.mp4');
    for (const label of ['Sound on', 'Play the video', 'Play the overview video']) {
      assert.ok(await hero.getByRole('button', { name: label, exact: true }).isVisible(), `/: video control ${label}`);
    }
    await layout(page, width, [beforeCtas.nth(0), h1, beforeCtas.nth(2), ...await bulletItems.all(), beforeCtas.last(), ...await buttons.all()], bullets, 'disc');
    if (evidence) await hero.screenshot({ path: join(evidence, `hero-${width}.png`), animations: 'disabled' });

    const about = await context.request.get(`${origin}/about`, { maxRedirects: 0 });
    assert.equal(about.status(), 200, '/about: direct GET status');
    assert.equal(about.headers().location, undefined, '/about: direct GET must not redirect');
    console.log('/about: direct GET 200, no Location');
    const footer = page.locator('footer');
    const company = footer.getByRole('heading', { name: 'Company', exact: true }).locator('..');
    const companyLinks = company.getByRole('link');
    assert.deepEqual((await companyLinks.allInnerTexts()).slice(0, 2), ['Why SatGate', 'About'], 'Company: About beside Why SatGate');
    assert.equal(await companyLinks.first().getAttribute('href'), '/why');
    assert.equal(await page.locator('a[href="/about"]').count(), 1, '/: one About link');
    const aboutLink = company.getByRole('link', { name: 'About', exact: true });
    assert.equal(await aboutLink.getAttribute('href'), '/about');
    await aboutLink.click();
    await page.waitForURL(`${origin}/about`);
    const article = page.locator('main > article');
    await article.waitFor();
    assert.equal(page.url(), `${origin}/about`, 'Company footer link resolves to /about');
    assert.equal(await page.title(), 'About | SatGate');
    assert.equal(await page.locator('link[rel="canonical"]').getAttribute('href'), canonical);
    assert.equal(await page.locator('h1').count(), 1, '/about: single H1');
    await countCopy(page, aboutCopy, '/about');
    const children = article.locator(':scope > *');
    await assertBlocks(children, ['H1', 'OL', 'P', 'P'],
      ['About', aboutCopy.slice(0, 5).join(' '), aboutCopy[5], aboutCopy[6]], '/about: article ends with footnote');
    const list = article.locator('ol');
    const items = list.locator(':scope > *');
    await assertBlocks(items, Array(5).fill('LI'), aboutCopy.slice(0, 5), '/about: five principles');
    assert.equal(await textOf(page.locator('main')), ['About', ...aboutCopy].join(' '), '/about: full visible main copy');
    assert.ok(await children.last().evaluate(footnote =>
      parseFloat(getComputedStyle(footnote).fontSize) < parseFloat(getComputedStyle(footnote.previousElementSibling).fontSize)), '/about: small footnote');
    await layout(page, width, [children.first(), ...await items.all(), children.nth(2), children.last()], list, 'decimal');
    if (evidence) {
      await writeFile(join(evidence, `about-${width}.txt`), await renderedText(page.locator('body')) + '\n');
      await page.screenshot({ path: join(evidence, `about-${width}.png`), fullPage: true, animations: 'disabled' });
    }
    const xml = await context.request.get(`${origin}/sitemap.xml`, { maxRedirects: 0 });
    assert.equal(xml.status(), 200);
    const locations = await page.evaluate(source => [...new DOMParser().parseFromString(source, 'application/xml').getElementsByTagName('loc')].map(loc => loc.textContent), await xml.text());
    assert.equal(locations.filter(url => url === canonical).length, 1, '/sitemap.xml: one About canonical');
    assert.equal((await context.request.get(`${origin}/why`, { maxRedirects: 0 })).status(), 200, '/why: still served');
    const platform = await context.request.get(`${origin}/platform`, { maxRedirects: 0 });
    assert.equal(platform.status(), 308, '/platform: permanent redirect');
    assert.equal(platform.headers().location, '/', '/platform: unchanged target');
    await context.close();
  }
  if (baseline) {
    assert.deepEqual(snapshots, JSON.parse(await readFile(baseline, 'utf8')), '/: unchanged exterior text and link targets at both widths');
    console.log('/: exterior visible text and link targets match baseline at both widths');
  }
  console.log('PASS homepage copy, unchanged hero controls, About copy and link, sitemap and redirects');
} finally {
  await browser.close();
}
