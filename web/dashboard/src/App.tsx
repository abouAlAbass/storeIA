import { useCallback, useEffect, useState } from 'react';
import {
  Sparkles,
  LayoutTemplate,
  ShoppingBag,
  LogOut,
  Store,
  Loader2,
  ExternalLink,
} from 'lucide-react';
import { api, ApiError } from './lib/api';
import { createDefaultPageSchema } from './lib/defaultSchema';
import type { UserSession } from './types/dashboard';
import type { PageSchema } from './types/sdui';
import { AuthView } from './components/AuthView';
import { OnboardingAI } from './components/OnboardingAI';
import { StructuredEditor } from './components/StructuredEditor';
import { OrdersTable } from './components/OrdersTable';

type SectionId = 'onboarding' | 'editor' | 'orders';

const NAV_ITEMS: ReadonlyArray<{
  id: SectionId;
  label: string;
  shortLabel: string;
  icon: typeof Sparkles;
}> = [
  { id: 'onboarding', label: 'Générateur IA', shortLabel: 'IA', icon: Sparkles },
  { id: 'editor', label: 'Éditeur & Aperçu', shortLabel: 'Éditeur', icon: LayoutTemplate },
  { id: 'orders', label: 'Commandes COD', shortLabel: 'Commandes', icon: ShoppingBag },
];

export function App() {
  const [session, setSession] = useState<UserSession | null>(null);
  const [authChecking, setAuthChecking] = useState(true);
  const [activeSection, setActiveSection] = useState<SectionId>('onboarding');

  const [schema, setSchema] = useState<PageSchema>(() => createDefaultPageSchema());
  const [storeName, setStoreName] = useState('Ma Boutique DZ');
  const [logoUrl, setLogoUrl] = useState('');
  const [pageTitle, setPageTitle] = useState('Page produit principale');
  const [pageStatus, setPageStatus] = useState<'draft' | 'published' | 'archived'>('draft');
  const [creditsRemaining, setCreditsRemaining] = useState<number | undefined>(undefined);

  const bootstrapSession = useCallback(async () => {
    setAuthChecking(true);
    try {
      const me = await api.getSession();
      setSession(me);
      if (me.store_name) setStoreName(me.store_name);
      if (typeof me.ai_credits_remaining === 'number') {
        setCreditsRemaining(me.ai_credits_remaining);
      }

      // Load existing storefront page draft if present
      try {
        const page = await api.getCurrentPage();
        setSchema(page.sdui_schema);
        setPageTitle(page.title);
        setPageStatus(page.status);
        if (page.store_name) setStoreName(page.store_name);
        if (page.logo_url) setLogoUrl(page.logo_url);
      } catch {
        // First-time seller without a saved page yet: keep default schema and stay on onboarding
      }
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        setSession(null);
      } else {
        setSession(null);
      }
    } finally {
      setAuthChecking(false);
    }
  }, []);

  useEffect(() => {
    void bootstrapSession();
  }, [bootstrapSession]);

  async function handleLogout() {
    try {
      await api.logout();
    } finally {
      setSession(null);
    }
  }

  if (authChecking) {
    return (
      <div className="min-h-screen bg-slate-50 flex items-center justify-center">
        <div className="flex items-center gap-2 text-sm text-slate-600">
          <Loader2 className="h-5 w-5 animate-spin text-slate-900" />
          Chargement du tableau de bord...
        </div>
      </div>
    );
  }

  if (!session) {
    return <AuthView onAuthenticated={() => void bootstrapSession()} />;
  }

  return (
    <div className="min-h-screen bg-slate-50 pb-20 lg:pb-8">
      {/* Top Header */}
      <header className="sticky top-0 z-30 border-b border-slate-200 bg-white/95 backdrop-blur">
        <div className="mx-auto max-w-7xl px-4 h-14 flex items-center justify-between gap-4">
          <div className="flex items-center gap-2.5 min-w-0">
            <div className="flex h-9 w-9 items-center justify-center rounded-xl bg-slate-900 text-white shrink-0">
              <Store className="h-4 w-4" />
            </div>
            <div className="min-w-0">
              <div className="text-sm font-bold text-slate-900 truncate">{storeName}</div>
              {session.subdomain && (
                <a
                  href={`/s/${session.subdomain}`}
                  target="_blank"
                  rel="noreferrer"
                  className="inline-flex items-center gap-1 text-[11px] text-slate-500 hover:text-slate-900 truncate"
                >
                  <span className="truncate">
                    {window.location.host}/s/{session.subdomain}
                  </span>
                  <ExternalLink className="h-3 w-3 shrink-0" />
                </a>
              )}
            </div>
          </div>

          {/* Desktop Navigation */}
          <nav className="hidden lg:flex items-center gap-1" aria-label="Navigation principale">
            {NAV_ITEMS.map((item) => {
              const Icon = item.icon;
              const active = activeSection === item.id;
              return (
                <button
                  key={item.id}
                  type="button"
                  onClick={() => setActiveSection(item.id)}
                  className={`min-h-10 inline-flex items-center gap-2 rounded-xl px-3.5 text-sm font-medium transition ${
                    active
                      ? 'bg-slate-900 text-white'
                      : 'text-slate-600 hover:bg-slate-100 hover:text-slate-900'
                  }`}
                >
                  <Icon className="h-4 w-4" />
                  {item.label}
                </button>
              );
            })}
          </nav>

          <button
            type="button"
            onClick={() => void handleLogout()}
            className="min-h-9 inline-flex items-center gap-1.5 rounded-xl border border-slate-200 px-3 text-xs font-medium text-slate-600 hover:bg-slate-100 hover:text-slate-900"
          >
            <LogOut className="h-3.5 w-3.5" />
            <span className="hidden sm:inline">Déconnexion</span>
          </button>
        </div>
      </header>

      {/* Main Content */}
      <main className="mx-auto max-w-7xl px-4 py-5">
        {activeSection === 'onboarding' && (
          <OnboardingAI
            creditsRemaining={creditsRemaining}
            onGenerated={(generatedSchema, remaining) => {
              setSchema(generatedSchema);
              setCreditsRemaining(remaining);
              if (generatedSchema.seo.title) {
                setPageTitle(generatedSchema.seo.title);
              }
              setActiveSection('editor');
            }}
          />
        )}

        {activeSection === 'editor' && (
          <StructuredEditor
            schema={schema}
            storeName={storeName}
            logoUrl={logoUrl}
            pageTitle={pageTitle}
            pageStatus={pageStatus}
            onChangeSchema={setSchema}
            onChangeStoreMeta={(nextName, nextLogo) => {
              setStoreName(nextName);
              setLogoUrl(nextLogo);
            }}
            onChangePageMeta={(nextTitle, nextStatus) => {
              setPageTitle(nextTitle);
              setPageStatus(nextStatus);
            }}
          />
        )}

        {activeSection === 'orders' && <OrdersTable />}
      </main>

      {/* Mobile Bottom Navigation */}
      <nav
        aria-label="Navigation mobile"
        className="fixed bottom-0 inset-x-0 z-30 border-t border-slate-200 bg-white lg:hidden pb-[env(safe-area-inset-bottom)]"
      >
        <div className="grid grid-cols-3 h-16">
          {NAV_ITEMS.map((item) => {
            const Icon = item.icon;
            const active = activeSection === item.id;
            return (
              <button
                key={item.id}
                type="button"
                onClick={() => setActiveSection(item.id)}
                className={`flex flex-col items-center justify-center gap-1 text-[11px] font-medium transition ${
                  active ? 'text-slate-900 font-semibold' : 'text-slate-500'
                }`}
              >
                <Icon className={`h-5 w-5 ${active ? 'text-slate-900' : 'text-slate-400'}`} />
                <span>{item.shortLabel}</span>
              </button>
            );
          })}
        </div>
      </nav>
    </div>
  );
}
