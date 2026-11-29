import type { Metadata } from 'next';
import { SiteFooter } from '../components/HomeClient';

const title = 'Why SatGate';
const description = "I believe in AI within limits. Limits don't make an agent less useful. The right limits are what let you trust it with real work.";

export const metadata: Metadata = {
  title: { absolute: title },
  description,
  alternates: { canonical: 'https://satgate.io/why' },
  openGraph: {
    title,
    description,
    url: 'https://satgate.io/why',
    type: 'website',
    images: [{ url: "/og.png", width: 1200, height: 630, alt: "SatGate: an economic firewall for AI agents" }],
  },
  twitter: {
    card: 'summary_large_image',
    title,
    description,
  },
};

export default function WhyPage() {
  const webPageJsonLd = {
    '@context': 'https://schema.org',
    '@type': 'WebPage',
    name: title,
    description,
    url: 'https://satgate.io/why',
    dateModified: '2026-11-29',
    isPartOf: { '@type': 'WebSite', name: 'SatGate', url: 'https://satgate.io' },
  };

  return (
    <div className="min-h-screen bg-black text-gray-100 font-sans">
      <script type="application/ld+json" dangerouslySetInnerHTML={{ __html: JSON.stringify(webPageJsonLd) }} />
      <main className="max-w-3xl mx-auto px-6 py-16">
        <h1 className="text-4xl font-bold mb-2">{title}</h1>
        <p className="text-gray-500 mb-12">Wayne Mattadeen, founder of SatGate</p>

        <div className="prose prose-invert prose-gray max-w-none space-y-8">
          <p className="text-gray-400 leading-relaxed">
            I&apos;m a follower of Jesus Christ, and my faith shapes how I think about authority. SatGate grew out of that.
          </p>
          <p className="text-gray-400 leading-relaxed">
            In Genesis, God put Adam in the garden &quot;to work it and take care of it.&quot; Adam was free to eat from any tree but one. That one boundary didn&apos;t make the garden smaller. It was part of what made it good.
          </p>
          <p className="text-gray-400 leading-relaxed">
            Jesus told a story about a master who left on a journey and put his money in his servants&apos; hands. Two of them put it to work. The third was afraid, so he buried it. When the master came home, each one gave an account, and the one who played it safe and did nothing was not praised.
          </p>
          <p className="text-gray-400 leading-relaxed">
            I think about both stories as AI agents arrive. We&apos;re handing software our money and our accounts. Some people give an agent everything and hope for the best. Others won&apos;t let it touch anything that matters. Neither one is stewardship.
          </p>
          <p className="text-gray-400 leading-relaxed">{description}</p>
          <div>
            <p className="text-gray-400 leading-relaxed mb-4">That belief is what SatGate is built on:</p>
            <ul className="list-disc pl-6 text-gray-400 leading-relaxed space-y-2">
              <li>You decide which accounts and tools an agent can use, and how much it can spend.</li>
              <li>Those limits sit outside the AI, so a bug, a bad prompt or a confused model can&apos;t go past them.</li>
              <li>SatGate checks them before the agent acts. For a trade, that means before the order reaches your broker. A refused order is never sent.</li>
              <li>SatGate keeps signed receipts that you, your accountant or anyone you show them to can check, with no need to trust the AI company.</li>
            </ul>
          </div>
          <p className="text-gray-400 leading-relaxed">
            Software isn&apos;t righteous, and an agent has no conscience to appeal to. SatGate can&apos;t make a bad rule wise. It enforces the owner&apos;s rules the same way every time and keeps a record. The wisdom still belongs to the person who sets them.
          </p>
          <p className="text-gray-400 leading-relaxed">
            You don&apos;t have to share my faith to use SatGate. You only have to want an agent you can trust.
          </p>
          <p className="text-gray-400 leading-relaxed">SatGate. AI within limits.</p>
        </div>
      </main>
      <SiteFooter />
    </div>
  );
}
