import type { Metadata } from 'next';
import { SiteFooter } from '../components/HomeClient';

export const metadata: Metadata = {
  title: 'About',
  description: 'Intelligence does not confer authority.',
  alternates: { canonical: 'https://satgate.io/about' },
};

export default function AboutPage() {
  return (
    <div className="min-h-screen bg-black text-gray-100 font-sans">
      <main className="max-w-3xl mx-auto px-6 py-16">
        <article>
          <h1 className="text-4xl font-bold mb-8">About</h1>
          <ol className="list-decimal pl-6 text-gray-400 leading-relaxed space-y-2 mb-8">
            <li>Intelligence does not confer authority.</li>
            <li>Signing in as a person should not give an AI agent that person&apos;s authority.</li>
            <li>Economic authority must be delegated on purpose, with limits, and revocable.</li>
            <li>Enforcement must sit outside the intelligence it governs.</li>
            <li>Every economic commitment must be accountable.</li>
          </ol>
          <p className="text-gray-400 leading-relaxed mb-8">
            We think the future of AI is accountable autonomy: agents free to act inside limits they can&apos;t change.
          </p>
          <p className="text-sm text-gray-500">These are our principles.</p>
        </article>
      </main>
      <SiteFooter />
    </div>
  );
}