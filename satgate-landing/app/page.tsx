import type { Metadata } from 'next';
import Link from 'next/link';
import { ArrowRight, Gauge, Hand, OctagonX, Receipt } from 'lucide-react';
import { SiteFooter } from './components/HomeClient';
import { tradingCopy } from './trading-copy';

// Owner approved, 2026-12-29.
const title = 'Give your AI agent controlled access to your real brokerage accounts.';
const tagline = 'Hard per-order, daily, and weekly dollar limits. Human approval above the amount you choose. One button to stop it. Quantum-resistant signed receipts.';
// Availability lives in these two lines.
const live = 'Connect your own Kalshi API keys in minutes (prediction markets).';
const early = 'Robinhood connections are running on our own accounts while we complete partner review.';
const metaTitle = 'SatGate: controlled access for AI agents to your trading accounts';
const description =
  'An economic firewall for AI agents. Set hard dollar limits, approve large orders, stop an agent with one button, and get quantum-resistant signed receipts.';
const signupUrl = 'https://cloud.satgate.io/cloud/signup?intent=trading';

export const metadata: Metadata = {
  title: { absolute: metaTitle },
  description,
  alternates: { canonical: 'https://satgate.io/' },
  openGraph: {
    title: metaTitle,
    description,
    url: 'https://satgate.io/',
    type: 'website',
    images: [{ url: '/og.png', width: 1200, height: 630, alt: 'SatGate: an economic firewall for AI agents' }],
  },
  twitter: { card: 'summary_large_image', title: metaTitle, description },
};

const controls = [
  {
    icon: Gauge,
    title: 'Hard dollar limits',
    text: 'Set dollar limits per order, per day and per week. An order over a limit is refused before it reaches your broker.',
  },
  {
    icon: Hand,
    title: 'Approval above your number',
    text: 'Pick a dollar amount. Any order above it that fits your limits waits for your yes, by email or in SatGate.',
  },
  {
    icon: OctagonX,
    title: 'One button to stop it',
    text: 'Stop an agent and its next call is turned away. Your other agents keep working.',
  },
  {
    icon: Receipt,
    title: 'Receipts anyone can check',
    text: 'Each new receipt from our hosted service is signed three times: Ed25519, plus ML-DSA and SLH-DSA, two NIST post-quantum standards.',
  },
];

const steps = [
  { title: 'Connect your broker', text: 'Paste your own Kalshi API keys (or join the Robinhood early-access list). Your keys stay in SatGate — your AI agent never sees them.' },
  { title: 'Set your limits', text: 'Choose what the agent can do and set its dollar limits.' },
  { title: 'Connect your agent', text: 'Each agent gets its own access to SatGate, never your broker login.' },
];

const boundaries = [
  'Your own AI agent trades in your own account. SatGate sets limits and keeps receipts, like a firewall.',
  'SatGate does not pick trades or give investment advice.',
  "SatGate's bill is a separate subscription and never comes out of your brokerage account.",
];

function SignupButton() {
  return (
    <a
      href={signupUrl}
      className="inline-flex items-center justify-center gap-2 rounded-lg bg-gradient-to-r from-purple-600 to-cyan-600 px-8 py-3 font-bold text-white shadow-lg shadow-purple-500/20 transition hover:from-purple-500 hover:to-cyan-500"
    >
      Connect with your own API key (Free 30 days) <ArrowRight size={16} aria-hidden="true" />
    </a>
  );
}

export default function HomePage() {
  const jsonLd = {
    '@context': 'https://schema.org',
    '@graph': [
      {
        '@type': 'Organization',
        name: 'SatGate',
        url: 'https://satgate.io',
        logo: 'https://satgate.io/logo_white_transparent.png',
        description: 'SatGate is an economic firewall for agent workloads. It checks budgets and permissions on each request. SatGate signs a receipt when it refuses an agent over a budget, a missing payment or a tool permission, and when an agent spends from a budget in Control.',
      },
      { '@type': 'WebSite', name: 'SatGate', url: 'https://satgate.io', publisher: { '@type': 'Organization', name: 'SatGate' } },
      { '@type': 'WebPage', name: metaTitle, url: 'https://satgate.io/', description, isPartOf: { '@type': 'WebSite', name: 'SatGate', url: 'https://satgate.io' } },
    ],
  };

  return (
    <div className="min-h-screen bg-black font-sans text-gray-100">
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: JSON.stringify(jsonLd) }} />
      <main>
        <section className="border-b border-gray-900 bg-[radial-gradient(circle_at_24%_0%,rgba(34,211,238,0.18),transparent_34%),radial-gradient(circle_at_80%_10%,rgba(168,85,247,0.14),transparent_32%)]">
          <div className="mx-auto max-w-5xl px-6 py-16 md:py-24">
            <p className="mb-5 font-mono text-sm text-cyan-300">An economic firewall for AI agents</p>
            <h1 className="mb-6 text-4xl font-extrabold tracking-tight md:text-6xl">{title}</h1>
            <p className="mb-8 max-w-3xl text-xl font-semibold text-white md:text-2xl">{tagline}</p>
            <div className="flex flex-wrap items-center gap-x-6 gap-y-4">
              <SignupButton />
              <a href="#proof" className="font-medium text-cyan-300 underline underline-offset-4 hover:text-cyan-200">Watch it refuse an order</a>
            </div>
            <p className="mt-3 text-sm text-gray-400">
              Free for 30 days, no card needed. Continue with Personal for <span className="whitespace-nowrap">$9.99 a month.</span>
            </p>
            <div className="mt-6 max-w-3xl space-y-2 text-base text-gray-300">
              <p><strong className="text-white">Live today (BYOK):</strong> {live}</p>
              <p>
                <strong className="text-white">Early access:</strong> {early}{' '}
                <a href={signupUrl} className="font-medium text-cyan-300 underline underline-offset-4 hover:text-cyan-200">Join the Robinhood waitlist →</a>
              </p>
            </div>
          </div>
        </section>

        <section className="mx-auto max-w-5xl px-6 pt-16" aria-labelledby="controls-title">
          <h2 id="controls-title" className="mb-8 text-3xl font-bold text-white">You set the rules. The agent can&apos;t change them.</h2>
          <ul className="grid gap-5 md:grid-cols-2">
            {controls.map(({ icon: Icon, title: name, text }) => (
              <li key={name} className="rounded-lg border border-gray-800 bg-black/60 p-6">
                <Icon size={24} className="mb-4 text-cyan-300" aria-hidden="true" />
                <h3 className="mb-2 text-xl font-bold text-white">{name}</h3>
                <p className="text-gray-300">{text}</p>
              </li>
            ))}
          </ul>
          <p className="mt-6">
            <Link href="/verify-evidence-pack" className="font-medium text-cyan-300 underline underline-offset-4 hover:text-cyan-200">Check a receipt yourself</Link>
          </p>
        </section>

        <section id="proof" className="mx-auto max-w-5xl scroll-mt-20 px-6 pt-16" aria-labelledby="proof-title">
          <h2 id="proof-title" className="mb-3 text-3xl font-bold text-white">Real account, real orders, real refusals</h2>
          <p className="mb-6 max-w-3xl text-gray-300">
            Two agents trade one real brokerage account through SatGate. One is refused on the owner&apos;s main account, buys $1 of Bitcoin, and is refused a $250 order the account could pay for. A $5 order waits for the owner&apos;s approval.
          </p>
          <video
            controls
            playsInline
            preload="none"
            poster="/satgate-demo-trading-poster.jpg"
            className="w-full rounded-xl border border-gray-800"
            aria-label="Narrated demo: two agents trade one real brokerage account through SatGate; one is refused on the owner's main account and over its $200 daily limit, a $5 order waits for the owner's approval, the owner revokes one agent while the other keeps trading, and the signed receipts pass the open-source verifier"
          >
            <source src="/satgate-demo-trading.mp4" type="video/mp4" />
          </video>
          <p className="mt-3 text-sm text-gray-500">The agents in the recording are scripted MCP clients. The orders are real: three Bitcoin buys, $7 in total. Account numbers are masked.</p>
        </section>

        <section className="mx-auto max-w-5xl px-6 pt-16" aria-labelledby="steps-title">
          <h2 id="steps-title" className="mb-8 text-3xl font-bold text-white">How it works</h2>
          <ol className="grid gap-5 md:grid-cols-3">
            {steps.map(({ title: name, text }, i) => (
              <li key={name} className="border-t-2 border-cyan-300 pt-4">
                <h3 className="mb-2 text-lg font-bold text-white">{i + 1}. {name}</h3>
                <p className="text-gray-300">{text}</p>
              </li>
            ))}
          </ol>
          <p className="mt-8 max-w-3xl text-gray-300">{tradingCopy.T3}</p>
          <p className="mt-4">
            <Link href="/trading" className="font-medium text-cyan-300 underline underline-offset-4 hover:text-cyan-200">See every limit and how it is counted</Link>
          </p>
        </section>

        <section className="mx-auto max-w-5xl px-6 pt-16" aria-labelledby="boundary-title">
          <h2 id="boundary-title" className="mb-5 text-3xl font-bold text-white">A firewall, not a trading app</h2>
          <ul className="max-w-3xl list-disc space-y-3 pl-5 text-gray-300 marker:text-cyan-300">
            {boundaries.map((line) => <li key={line}>{line}</li>)}
          </ul>
        </section>

        <section className="mx-auto max-w-5xl px-6 py-16" aria-labelledby="platform-title">
          <div className="rounded-lg border border-gray-800 bg-gray-950 p-6 md:p-8">
            <h2 id="platform-title" className="mb-2 text-xl font-bold text-white">Agents that do more than trade</h2>
            <p className="mb-4 max-w-3xl text-gray-400">The same firewall caps what your agents spend on APIs and tools, and charges external agents before they use yours.</p>
            <Link href="/gateway" className="font-medium text-cyan-300 underline underline-offset-4 hover:text-cyan-200">See the platform</Link>
          </div>
          <div className="mt-12">
            <SignupButton />
          </div>
          <p className="mt-6 text-sm text-gray-500">SatGate is not affiliated with or endorsed by Kalshi or Robinhood.</p>
        </section>
      </main>
      <SiteFooter />
    </div>
  );
}
