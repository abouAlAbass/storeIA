import { useEffect, useState, type ChangeEvent } from 'react';
import {
  Type,
  Package,
  Palette,
  SlidersHorizontal,
  Save,
  Rocket,
  Plus,
  Trash2,
  Upload,
  Loader2,
  CheckCircle2,
  AlertCircle,
  Eye,
  Edit3,
} from 'lucide-react';
import { api, ApiError } from '../lib/api';
import { compressAndUploadProductImage } from '../lib/imageUpload';
import type { StoreIntegrations } from '../types/dashboard';
import {
  computeContrastYIQ,
  type BenefitIcon,
  type BenefitItem,
  type Block,
  type CODFormBlockProps,
  type HeroBlockProps,
  type OfferPack,
  type OfferPacksBlockProps,
  type PageSchema,
  type ReviewItem,
  type ReviewsBlockProps,
  type StickyFooterCTAProps,
} from '../types/sdui';
import { LivePreviewFrame } from './LivePreviewFrame';

type EditorTab = 'texts' | 'packs' | 'design' | 'pixels';

interface StructuredEditorProps {
  schema: PageSchema;
  storeName: string;
  logoUrl: string;
  pageTitle: string;
  pageStatus: 'draft' | 'published' | 'archived';
  onChangeSchema: (next: PageSchema) => void;
  onChangeStoreMeta: (storeName: string, logoUrl: string) => void;
  onChangePageMeta: (title: string, status: 'draft' | 'published' | 'archived') => void;
}

const PRESET_COLORS = ['#0F172A', '#059669', '#DC2626', '#2563EB', '#7C3AED', '#EA580C', '#CA8A04'];
const BENEFIT_ICONS: ReadonlyArray<{ value: BenefitIcon; label: string }> = [
  { value: 'truck', label: 'Camion (Livraison)' },
  { value: 'shield', label: 'Bouclier (Garantie)' },
  { value: 'check', label: 'Validation' },
  { value: 'sparkles', label: 'Qualité' },
  { value: 'clock', label: 'Rapidité' },
  { value: 'phone', label: 'Support' },
  { value: 'gift', label: 'Cadeau' },
  { value: 'star', label: 'Étoile' },
];

export function StructuredEditor({
  schema,
  storeName,
  logoUrl,
  pageTitle,
  pageStatus,
  onChangeSchema,
  onChangeStoreMeta,
  onChangePageMeta,
}: StructuredEditorProps) {
  const [activeTab, setActiveTab] = useState<EditorTab>('texts');
  const [mobilePane, setMobilePane] = useState<'editor' | 'preview'>('editor');

  const [saving, setSaving] = useState(false);
  const [publishing, setPublishing] = useState(false);
  const [uploadingHero, setUploadingHero] = useState(false);
  const [toast, setToast] = useState<{ kind: 'success' | 'error'; text: string } | null>(null);

  // Store integrations state (Pixels & Yalidine)
  const [integrations, setIntegrations] = useState<StoreIntegrations | null>(null);
  const [metaPixelId, setMetaPixelId] = useState('');
  const [metaCapiToken, setMetaCapiToken] = useState('');
  const [tiktokPixelId, setTiktokPixelId] = useState('');
  const [tiktokToken, setTiktokToken] = useState('');
  const [yalidineApiId, setYalidineApiId] = useState('');
  const [yalidineApiToken, setYalidineApiToken] = useState('');
  const [yalidineFromWilaya, setYalidineFromWilaya] = useState('16');
  const [whatsappPhone, setWhatsappPhone] = useState('');
  const [savingIntegrations, setSavingIntegrations] = useState(false);

  useEffect(() => {
    let active = true;
    api
      .getStoreIntegrations()
      .then((data) => {
        if (!active) return;
        setIntegrations(data);
        setMetaPixelId(data.meta_pixel_id ?? '');
        setTiktokPixelId(data.tiktok_pixel_id ?? '');
        setYalidineFromWilaya(String(data.yalidine_from_wilaya_id || 16));
        setWhatsappPhone(data.whatsapp_phone ?? '');
      })
      .catch(() => {
        // Non-blocking if store integrations endpoint hasn't been configured yet
      });
    return () => {
      active = false;
    };
  }, []);

  function notify(kind: 'success' | 'error', text: string) {
    setToast({ kind, text });
    window.setTimeout(() => {
      setToast((prev) => (prev?.text === text ? null : prev));
    }, 4000);
  }

  function updateBlock<T extends Block['type']>(
    type: T,
    updater: (
      props: { [B in Block as B['type']]: B['props'] }[T],
    ) => { [B in Block as B['type']]: B['props'] }[T],
  ) {
    const nextBlocks = schema.blocks.map((block) => {
      if (block.type !== type) return block;
      const typedProps = block.props as { [B in Block as B['type']]: B['props'] }[T];
      return {
        ...block,
        props: updater(typedProps),
      } as Block;
    });
    onChangeSchema({ ...schema, blocks: nextBlocks });
  }

  const heroBlock = schema.blocks.find((b): b is Extract<Block, { type: 'hero' }> => b.type === 'hero');
  const packsBlock = schema.blocks.find(
    (b): b is Extract<Block, { type: 'offer_packs' }> => b.type === 'offer_packs',
  );
  const codBlock = schema.blocks.find(
    (b): b is Extract<Block, { type: 'cod_form' }> => b.type === 'cod_form',
  );
  const benefitsBlock = schema.blocks.find(
    (b): b is Extract<Block, { type: 'benefits_grid' }> => b.type === 'benefits_grid',
  );
  const reviewsBlock = schema.blocks.find(
    (b): b is Extract<Block, { type: 'reviews' }> => b.type === 'reviews',
  );
  const stickyBlock = schema.blocks.find(
    (b): b is Extract<Block, { type: 'sticky_footer_cta' }> => b.type === 'sticky_footer_cta',
  );

  async function handleHeroImageUpload(e: ChangeEvent<HTMLInputElement>) {
    const file = e.target.files?.[0];
    if (!file) return;
    setUploadingHero(true);
    try {
      const uploaded = await compressAndUploadProductImage(file);
      updateBlock('hero', (props: HeroBlockProps) => ({
        ...props,
        image_url: uploaded.fullUrl,
      }));
      notify('success', 'Photo compressée en WebP et uploadée sur R2.');
    } catch (err) {
      notify('error', err instanceof Error ? err.message : "Erreur d'upload R2");
    } finally {
      setUploadingHero(false);
      e.target.value = '';
    }
  }

  async function handleSaveDraft() {
    setSaving(true);
    try {
      const saved = await api.saveCurrentPage({
        title: pageTitle || heroBlock?.props.headline || 'Ma page produit',
        sdui_schema: schema,
      });
      onChangePageMeta(saved.title, saved.status);
      notify('success', 'Brouillon enregistré avec succès.');
    } catch (err) {
      notify('error', err instanceof ApiError ? err.message : 'Erreur lors de la sauvegarde.');
    } finally {
      setSaving(false);
    }
  }

  async function handlePublish() {
    setPublishing(true);
    try {
      await api.saveCurrentPage({
        title: pageTitle || heroBlock?.props.headline || 'Ma page produit',
        sdui_schema: schema,
      });
      const published = await api.publishCurrentPage();
      onChangePageMeta(published.title, published.status);
      notify('success', 'Page publiée en ligne !');
    } catch (err) {
      notify('error', err instanceof ApiError ? err.message : 'Erreur lors de la publication.');
    } finally {
      setPublishing(false);
    }
  }

  async function handleSaveIntegrations() {
    setSavingIntegrations(true);
    try {
      const updated = await api.updateStoreIntegrations({
        store_name: storeName.trim() || undefined,
        logo_url: logoUrl.trim(),
        whatsapp_phone: whatsappPhone.trim(),
        meta_pixel_id: metaPixelId.trim(),
        meta_capi_token: metaCapiToken.trim() || undefined,
        tiktok_pixel_id: tiktokPixelId.trim(),
        tiktok_access_token: tiktokToken.trim() || undefined,
        yalidine_api_id: yalidineApiId.trim() || undefined,
        yalidine_api_token: yalidineApiToken.trim() || undefined,
        yalidine_from_wilaya_id: Number.parseInt(yalidineFromWilaya, 10) || 16,
      });
      setIntegrations(updated);
      setMetaCapiToken('');
      setTiktokToken('');
      setYalidineApiId('');
      setYalidineApiToken('');
      notify('success', 'Pixels et paramètres Yalidine chiffrés et enregistrés.');
    } catch (err) {
      notify('error', err instanceof ApiError ? err.message : 'Erreur lors de la sauvegarde.');
    } finally {
      setSavingIntegrations(false);
    }
  }

  function addOfferPack() {
    if (!packsBlock) return;
    const count = packsBlock.props.packs.length;
    if (count >= 6) return;
    const basePrice = heroBlock?.props.price_dzd ?? 4500;
    const nextQty = count + 1;
    const newPack: OfferPack = {
      id: `pack-${Date.now()}`,
      label: `${nextQty} pièces`,
      quantity: nextQty,
      price_dzd: Math.round(basePrice * nextQty * 0.9),
      compare_at_price_dzd: basePrice * nextQty,
      badge: nextQty >= 2 ? 'Livraison gratuite' : undefined,
      free_shipping: nextQty >= 2,
      is_default: false,
    };
    updateBlock('offer_packs', (p: OfferPacksBlockProps) => ({
      ...p,
      packs: [...p.packs, newPack],
    }));
  }

  function updateOfferPack(index: number, patch: Partial<OfferPack>) {
    updateBlock('offer_packs', (p: OfferPacksBlockProps) => ({
      ...p,
      packs: p.packs.map((pack, i) => {
        if (patch.is_default === true) {
          return i === index ? { ...pack, ...patch, is_default: true } : { ...pack, is_default: false };
        }
        return i === index ? { ...pack, ...patch } : pack;
      }),
    }));
  }

  function removeOfferPack(index: number) {
    updateBlock('offer_packs', (p: OfferPacksBlockProps) => {
      if (p.packs.length <= 1) return p;
      const next = p.packs.filter((_, i) => i !== index);
      if (!next.some((pk) => pk.is_default) && next[0]) {
        next[0] = { ...next[0], is_default: true };
      }
      return { ...p, packs: next };
    });
  }

  const brandPrimary = schema.theme.brand_primary || '#0F172A';
  const brandSurface = schema.theme.brand_surface || '#FFFFFF';
  const contrastPreview = computeContrastYIQ(brandPrimary);

  return (
    <div className="space-y-4">
      {/* Action Bar */}
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-slate-200 bg-white p-3 sm:p-4 shadow-xs">
        <div className="flex items-center gap-2.5 min-w-0">
          <span
            className={`inline-flex items-center rounded-full px-2.5 py-0.5 text-xs font-medium ${
              pageStatus === 'published'
                ? 'bg-emerald-100 text-emerald-800'
                : 'bg-amber-100 text-amber-800'
            }`}
          >
            {pageStatus === 'published' ? 'Publiée' : 'Brouillon'}
          </span>
          <input
            type="text"
            value={pageTitle}
            onChange={(e) => onChangePageMeta(e.target.value, pageStatus)}
            placeholder="Titre de la page"
            className="min-w-0 flex-1 rounded-lg border border-transparent hover:border-slate-200 focus:border-slate-900 px-2 py-1 text-sm font-semibold text-slate-900 focus:outline-none"
          />
        </div>

        <div className="flex items-center gap-2 w-full sm:w-auto">
          <button
            type="button"
            disabled={saving}
            onClick={handleSaveDraft}
            className="flex-1 sm:flex-none min-h-10 inline-flex items-center justify-center gap-1.5 rounded-xl border border-slate-300 bg-white px-3.5 text-xs sm:text-sm font-medium text-slate-800 hover:bg-slate-50 disabled:opacity-60"
          >
            {saving ? <Loader2 className="h-4 w-4 animate-spin" /> : <Save className="h-4 w-4" />}
            Enregistrer
          </button>
          <button
            type="button"
            disabled={publishing}
            onClick={handlePublish}
            className="flex-1 sm:flex-none min-h-10 inline-flex items-center justify-center gap-1.5 rounded-xl bg-slate-900 px-4 text-xs sm:text-sm font-semibold text-white hover:bg-slate-800 disabled:opacity-60"
          >
            {publishing ? (
              <Loader2 className="h-4 w-4 animate-spin" />
            ) : (
              <Rocket className="h-4 w-4" />
            )}
            Publier
          </button>
        </div>
      </div>

      {toast && (
        <div
          className={`flex items-center gap-2 rounded-xl border px-3.5 py-2.5 text-xs sm:text-sm ${
            toast.kind === 'success'
              ? 'border-emerald-200 bg-emerald-50 text-emerald-800'
              : 'border-red-200 bg-red-50 text-red-700'
          }`}
        >
          {toast.kind === 'success' ? (
            <CheckCircle2 className="h-4 w-4 shrink-0" />
          ) : (
            <AlertCircle className="h-4 w-4 shrink-0" />
          )}
          <span>{toast.text}</span>
        </div>
      )}

      {/* Mobile Toggle: Editor vs Live Preview */}
      <div className="grid grid-cols-2 gap-1 rounded-xl bg-slate-200/70 p-1 lg:hidden">
        <button
          type="button"
          onClick={() => setMobilePane('editor')}
          className={`min-h-10 inline-flex items-center justify-center gap-1.5 rounded-lg text-sm font-medium ${
            mobilePane === 'editor' ? 'bg-white text-slate-900 shadow-xs' : 'text-slate-600'
          }`}
        >
          <Edit3 className="h-4 w-4" />
          Éditer
        </button>
        <button
          type="button"
          onClick={() => setMobilePane('preview')}
          className={`min-h-10 inline-flex items-center justify-center gap-1.5 rounded-lg text-sm font-medium ${
            mobilePane === 'preview' ? 'bg-white text-slate-900 shadow-xs' : 'text-slate-600'
          }`}
        >
          <Eye className="h-4 w-4" />
          Aperçu Mobile
        </button>
      </div>

      {/* Main Split View: Left Structured Tabs / Right 390x844 Iframe */}
      <div className="grid grid-cols-1 lg:grid-cols-12 gap-6 items-start">
        <div
          className={`lg:col-span-7 space-y-4 ${
            mobilePane === 'preview' ? 'hidden lg:block' : 'block'
          }`}
        >
          {/* 4 Structured Tabs */}
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-1.5 rounded-2xl border border-slate-200 bg-white p-1.5 shadow-xs">
            {(
              [
                { id: 'texts', label: 'Textes', icon: Type },
                { id: 'packs', label: 'Packs', icon: Package },
                { id: 'design', label: 'Design', icon: Palette },
                { id: 'pixels', label: 'Pixels / Livraison', icon: SlidersHorizontal },
              ] as const
            ).map((tab) => {
              const Icon = tab.icon;
              const active = activeTab === tab.id;
              return (
                <button
                  key={tab.id}
                  type="button"
                  onClick={() => setActiveTab(tab.id)}
                  className={`min-h-11 inline-flex items-center justify-center gap-1.5 rounded-xl px-2.5 text-xs sm:text-sm font-medium transition ${
                    active
                      ? 'bg-slate-900 text-white shadow-xs'
                      : 'text-slate-600 hover:bg-slate-100 hover:text-slate-900'
                  }`}
                >
                  <Icon className="h-4 w-4 shrink-0" />
                  <span className="truncate">{tab.label}</span>
                </button>
              );
            })}
          </div>

          {/* TAB 1: TEXTES */}
          {activeTab === 'texts' && (
            <div className="space-y-4">
              {/* Locale & SEO */}
              <div className="rounded-2xl border border-slate-200 bg-white p-4 space-y-3">
                <h3 className="text-sm font-semibold text-slate-900">Langue &amp; SEO</h3>
                <div className="grid grid-cols-2 gap-2">
                  <button
                    type="button"
                    onClick={() => onChangeSchema({ ...schema, locale: 'ar' })}
                    className={`min-h-10 rounded-xl border text-sm font-medium ${
                      schema.locale === 'ar'
                        ? 'border-slate-900 bg-slate-900 text-white'
                        : 'border-slate-200 text-slate-700'
                    }`}
                  >
                    العربية (RTL)
                  </button>
                  <button
                    type="button"
                    onClick={() => onChangeSchema({ ...schema, locale: 'fr' })}
                    className={`min-h-10 rounded-xl border text-sm font-medium ${
                      schema.locale === 'fr'
                        ? 'border-slate-900 bg-slate-900 text-white'
                        : 'border-slate-200 text-slate-700'
                    }`}
                  >
                    Français (LTR)
                  </button>
                </div>
                <div>
                  <label className="block text-xs font-medium text-slate-700 mb-1">Titre SEO</label>
                  <input
                    type="text"
                    maxLength={160}
                    value={schema.seo.title ?? ''}
                    onChange={(e) =>
                      onChangeSchema({ ...schema, seo: { ...schema.seo, title: e.target.value } })
                    }
                    className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm focus:border-slate-900 focus:outline-none"
                  />
                </div>
              </div>

              {/* Hero Section */}
              {heroBlock && (
                <div className="rounded-2xl border border-slate-200 bg-white p-4 space-y-3">
                  <div className="flex items-center justify-between">
                    <h3 className="text-sm font-semibold text-slate-900">Section Hero</h3>
                    <label className="inline-flex items-center gap-1.5 rounded-lg border border-slate-300 bg-slate-50 px-2.5 py-1.5 text-xs font-medium text-slate-700 cursor-pointer hover:bg-slate-100">
                      {uploadingHero ? (
                        <Loader2 className="h-3.5 w-3.5 animate-spin" />
                      ) : (
                        <Upload className="h-3.5 w-3.5" />
                      )}
                      Changer photo (WebP R2)
                      <input
                        type="file"
                        accept="image/*"
                        onChange={handleHeroImageUpload}
                        className="hidden"
                      />
                    </label>
                  </div>

                  <div>
                    <label className="block text-xs font-medium text-slate-700 mb-1">Badge promo</label>
                    <input
                      type="text"
                      maxLength={64}
                      value={heroBlock.props.badge ?? ''}
                      onChange={(e) =>
                        updateBlock('hero', (p) => ({ ...p, badge: e.target.value }))
                      }
                      className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm focus:border-slate-900 focus:outline-none"
                    />
                  </div>

                  <div>
                    <label className="block text-xs font-medium text-slate-700 mb-1">
                      Titre principal (Headline)
                    </label>
                    <input
                      type="text"
                      maxLength={160}
                      value={heroBlock.props.headline}
                      onChange={(e) =>
                        updateBlock('hero', (p) => ({ ...p, headline: e.target.value }))
                      }
                      className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm focus:border-slate-900 focus:outline-none"
                    />
                  </div>

                  <div>
                    <label className="block text-xs font-medium text-slate-700 mb-1">Sous-titre</label>
                    <textarea
                      rows={2}
                      value={heroBlock.props.subheadline ?? ''}
                      onChange={(e) =>
                        updateBlock('hero', (p) => ({ ...p, subheadline: e.target.value }))
                      }
                      className="w-full rounded-xl border border-slate-300 p-2.5 text-sm focus:border-slate-900 focus:outline-none"
                    />
                  </div>

                  <div className="grid grid-cols-2 gap-3">
                    <div>
                      <label className="block text-xs font-medium text-slate-700 mb-1">
                        Prix (DZD)
                      </label>
                      <input
                        type="number"
                        min={0}
                        value={heroBlock.props.price_dzd}
                        onChange={(e) =>
                          updateBlock('hero', (p) => ({
                            ...p,
                            price_dzd: Math.max(0, Number.parseInt(e.target.value, 10) || 0),
                          }))
                        }
                        className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm focus:border-slate-900 focus:outline-none"
                      />
                    </div>
                    <div>
                      <label className="block text-xs font-medium text-slate-700 mb-1">
                        Prix barré (DZD)
                      </label>
                      <input
                        type="number"
                        min={0}
                        value={heroBlock.props.compare_at_price_dzd ?? 0}
                        onChange={(e) =>
                          updateBlock('hero', (p) => ({
                            ...p,
                            compare_at_price_dzd: Math.max(0, Number.parseInt(e.target.value, 10) || 0),
                          }))
                        }
                        className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm focus:border-slate-900 focus:outline-none"
                      />
                    </div>
                  </div>

                  <div>
                    <label className="block text-xs font-medium text-slate-700 mb-1">
                      Texte bouton CTA
                    </label>
                    <input
                      type="text"
                      maxLength={80}
                      value={heroBlock.props.cta_label}
                      onChange={(e) =>
                        updateBlock('hero', (p) => ({ ...p, cta_label: e.target.value }))
                      }
                      className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm focus:border-slate-900 focus:outline-none"
                    />
                  </div>
                </div>
              )}

              {/* Benefits */}
              {benefitsBlock && (
                <div className="rounded-2xl border border-slate-200 bg-white p-4 space-y-3">
                  <h3 className="text-sm font-semibold text-slate-900">Avantages produit</h3>
                  <input
                    type="text"
                    value={benefitsBlock.props.title}
                    onChange={(e) =>
                      updateBlock('benefits_grid', (p) => ({ ...p, title: e.target.value }))
                    }
                    className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm focus:border-slate-900 focus:outline-none"
                  />
                  <div className="space-y-2.5">
                    {benefitsBlock.props.items.map((item: BenefitItem, idx: number) => (
                      <div
                        key={idx}
                        className="rounded-xl border border-slate-200 bg-slate-50 p-3 space-y-2"
                      >
                        <div className="flex gap-2">
                          <select
                            value={item.icon ?? 'check'}
                            onChange={(e) =>
                              updateBlock('benefits_grid', (p) => ({
                                ...p,
                                items: p.items.map((it, i) =>
                                  i === idx ? { ...it, icon: e.target.value as BenefitIcon } : it,
                                ),
                              }))
                            }
                            className="min-h-10 rounded-lg border border-slate-300 bg-white px-2 text-xs"
                          >
                            {BENEFIT_ICONS.map((ic) => (
                              <option key={ic.value} value={ic.value}>
                                {ic.label}
                              </option>
                            ))}
                          </select>
                          <input
                            type="text"
                            value={item.title}
                            onChange={(e) =>
                              updateBlock('benefits_grid', (p) => ({
                                ...p,
                                items: p.items.map((it, i) =>
                                  i === idx ? { ...it, title: e.target.value } : it,
                                ),
                              }))
                            }
                            className="flex-1 min-h-10 rounded-lg border border-slate-300 bg-white px-3 text-sm"
                          />
                        </div>
                        <input
                          type="text"
                          value={item.description ?? ''}
                          onChange={(e) =>
                            updateBlock('benefits_grid', (p) => ({
                              ...p,
                              items: p.items.map((it, i) =>
                                i === idx ? { ...it, description: e.target.value } : it,
                              ),
                            }))
                          }
                          placeholder="Description courte"
                          className="w-full min-h-9 rounded-lg border border-slate-300 bg-white px-3 text-xs"
                        />
                      </div>
                    ))}
                  </div>
                </div>
              )}

              {/* Reviews & Sticky CTA */}
              {reviewsBlock && (
                <div className="rounded-2xl border border-slate-200 bg-white p-4 space-y-3">
                  <h3 className="text-sm font-semibold text-slate-900">Avis clients</h3>
                  {reviewsBlock.props.items.map((rev: ReviewItem, idx: number) => (
                    <div
                      key={idx}
                      className="rounded-xl border border-slate-200 bg-slate-50 p-3 space-y-2"
                    >
                      <div className="grid grid-cols-2 gap-2">
                        <input
                          type="text"
                          value={rev.author}
                          onChange={(e) =>
                            updateBlock('reviews', (p: ReviewsBlockProps) => ({
                              ...p,
                              items: p.items.map((r, i) =>
                                i === idx ? { ...r, author: e.target.value } : r,
                              ),
                            }))
                          }
                          placeholder="Nom du client"
                          className="min-h-9 rounded-lg border border-slate-300 bg-white px-2.5 text-xs"
                        />
                        <input
                          type="text"
                          value={rev.wilaya ?? ''}
                          onChange={(e) =>
                            updateBlock('reviews', (p: ReviewsBlockProps) => ({
                              ...p,
                              items: p.items.map((r, i) =>
                                i === idx ? { ...r, wilaya: e.target.value } : r,
                              ),
                            }))
                          }
                          placeholder="Wilaya"
                          className="min-h-9 rounded-lg border border-slate-300 bg-white px-2.5 text-xs"
                        />
                      </div>
                      <textarea
                        rows={2}
                        value={rev.comment}
                        onChange={(e) =>
                          updateBlock('reviews', (p: ReviewsBlockProps) => ({
                            ...p,
                            items: p.items.map((r, i) =>
                              i === idx ? { ...r, comment: e.target.value } : r,
                            ),
                          }))
                        }
                        className="w-full rounded-lg border border-slate-300 bg-white p-2 text-xs"
                      />
                    </div>
                  ))}
                </div>
              )}

              {stickyBlock && (
                <div className="rounded-2xl border border-slate-200 bg-white p-4 space-y-3">
                  <h3 className="text-sm font-semibold text-slate-900">Barre CTA fixe (mobile)</h3>
                  <div className="grid grid-cols-2 gap-3">
                    <input
                      type="text"
                      value={stickyBlock.props.label}
                      onChange={(e) =>
                        updateBlock('sticky_footer_cta', (p: StickyFooterCTAProps) => ({
                          ...p,
                          label: e.target.value,
                        }))
                      }
                      placeholder="Libellé bouton"
                      className="min-h-10 rounded-xl border border-slate-300 px-3 text-sm"
                    />
                    <input
                      type="number"
                      min={0}
                      value={stickyBlock.props.price_dzd ?? 0}
                      onChange={(e) =>
                        updateBlock('sticky_footer_cta', (p: StickyFooterCTAProps) => ({
                          ...p,
                          price_dzd: Math.max(0, Number.parseInt(e.target.value, 10) || 0),
                        }))
                      }
                      placeholder="Prix DZD"
                      className="min-h-10 rounded-xl border border-slate-300 px-3 text-sm"
                    />
                  </div>
                </div>
              )}
            </div>
          )}

          {/* TAB 2: PACKS */}
          {activeTab === 'packs' && packsBlock && (
            <div className="rounded-2xl border border-slate-200 bg-white p-4 space-y-4">
              <div className="flex items-center justify-between">
                <div>
                  <h3 className="text-sm font-semibold text-slate-900">Offres &amp; Packs (Bundles)</h3>
                  <p className="text-xs text-slate-500">
                    Augmentez votre panier moyen avec des packs 2 ou 3 pièces.
                  </p>
                </div>
                <button
                  type="button"
                  disabled={packsBlock.props.packs.length >= 6}
                  onClick={addOfferPack}
                  className="min-h-10 inline-flex items-center gap-1 rounded-xl bg-slate-900 px-3 text-xs font-semibold text-white hover:bg-slate-800 disabled:opacity-50"
                >
                  <Plus className="h-4 w-4" />
                  Ajouter pack
                </button>
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div>
                  <label className="block text-xs font-medium text-slate-700 mb-1">
                    Titre de la section
                  </label>
                  <input
                    type="text"
                    value={packsBlock.props.title}
                    onChange={(e) =>
                      updateBlock('offer_packs', (p) => ({ ...p, title: e.target.value }))
                    }
                    className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm"
                  />
                </div>
                <div>
                  <label className="block text-xs font-medium text-slate-700 mb-1">Sous-titre</label>
                  <input
                    type="text"
                    value={packsBlock.props.subtitle ?? ''}
                    onChange={(e) =>
                      updateBlock('offer_packs', (p) => ({ ...p, subtitle: e.target.value }))
                    }
                    className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm"
                  />
                </div>
              </div>

              <div className="space-y-3">
                {packsBlock.props.packs.map((pack, idx) => (
                  <div
                    key={pack.id}
                    className="rounded-xl border border-slate-200 bg-slate-50 p-3.5 space-y-3"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-xs font-semibold text-slate-700">Pack #{idx + 1}</span>
                      <div className="flex items-center gap-3">
                        <label className="inline-flex items-center gap-1.5 text-xs text-slate-700">
                          <input
                            type="radio"
                            name="default-pack"
                            checked={Boolean(pack.is_default)}
                            onChange={() => updateOfferPack(idx, { is_default: true })}
                          />
                          Par défaut
                        </label>
                        {packsBlock.props.packs.length > 1 && (
                          <button
                            type="button"
                            onClick={() => removeOfferPack(idx)}
                            className="text-slate-400 hover:text-red-600 p-1"
                            aria-label="Supprimer le pack"
                          >
                            <Trash2 className="h-4 w-4" />
                          </button>
                        )}
                      </div>
                    </div>

                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                      <div>
                        <label className="block text-[11px] font-medium text-slate-600 mb-1">
                          Libellé
                        </label>
                        <input
                          type="text"
                          value={pack.label}
                          onChange={(e) => updateOfferPack(idx, { label: e.target.value })}
                          className="w-full min-h-10 rounded-lg border border-slate-300 bg-white px-3 text-sm"
                        />
                      </div>
                      <div>
                        <label className="block text-[11px] font-medium text-slate-600 mb-1">
                          Badge (optionnel)
                        </label>
                        <input
                          type="text"
                          value={pack.badge ?? ''}
                          onChange={(e) => updateOfferPack(idx, { badge: e.target.value })}
                          placeholder="Ex: Livraison gratuite"
                          className="w-full min-h-10 rounded-lg border border-slate-300 bg-white px-3 text-sm"
                        />
                      </div>
                    </div>

                    <div className="grid grid-cols-3 gap-2.5">
                      <div>
                        <label className="block text-[11px] font-medium text-slate-600 mb-1">
                          Quantité
                        </label>
                        <input
                          type="number"
                          min={1}
                          max={20}
                          value={pack.quantity}
                          onChange={(e) =>
                            updateOfferPack(idx, {
                              quantity: Math.max(1, Number.parseInt(e.target.value, 10) || 1),
                            })
                          }
                          className="w-full min-h-10 rounded-lg border border-slate-300 bg-white px-2.5 text-sm"
                        />
                      </div>
                      <div>
                        <label className="block text-[11px] font-medium text-slate-600 mb-1">
                          Prix DZD
                        </label>
                        <input
                          type="number"
                          min={0}
                          value={pack.price_dzd}
                          onChange={(e) =>
                            updateOfferPack(idx, {
                              price_dzd: Math.max(0, Number.parseInt(e.target.value, 10) || 0),
                            })
                          }
                          className="w-full min-h-10 rounded-lg border border-slate-300 bg-white px-2.5 text-sm"
                        />
                      </div>
                      <div>
                        <label className="block text-[11px] font-medium text-slate-600 mb-1">
                          Prix barré
                        </label>
                        <input
                          type="number"
                          min={0}
                          value={pack.compare_at_price_dzd ?? 0}
                          onChange={(e) =>
                            updateOfferPack(idx, {
                              compare_at_price_dzd: Math.max(
                                0,
                                Number.parseInt(e.target.value, 10) || 0,
                              ),
                            })
                          }
                          className="w-full min-h-10 rounded-lg border border-slate-300 bg-white px-2.5 text-sm"
                        />
                      </div>
                    </div>

                    <label className="inline-flex items-center gap-2 text-xs font-medium text-slate-700">
                      <input
                        type="checkbox"
                        checked={Boolean(pack.free_shipping)}
                        onChange={(e) => updateOfferPack(idx, { free_shipping: e.target.checked })}
                        className="h-4 w-4 rounded border-slate-300"
                      />
                      Inclure la livraison gratuite sur ce pack
                    </label>
                  </div>
                ))}
              </div>
            </div>
          )}

          {/* TAB 3: DESIGN / COULEURS */}
          {activeTab === 'design' && (
            <div className="rounded-2xl border border-slate-200 bg-white p-4 space-y-5">
              <div>
                <h3 className="text-sm font-semibold text-slate-900">Identité &amp; Couleurs</h3>
                <p className="text-xs text-slate-500">
                  Le contraste texte (YIQ) est calculé automatiquement côté serveur pour les boutons.
                </p>
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div>
                  <label className="block text-xs font-medium text-slate-700 mb-1">
                    Nom affiché de la boutique
                  </label>
                  <input
                    type="text"
                    value={storeName}
                    onChange={(e) => onChangeStoreMeta(e.target.value, logoUrl)}
                    className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm"
                  />
                </div>
                <div>
                  <label className="block text-xs font-medium text-slate-700 mb-1">
                    URL du logo (optionnel)
                  </label>
                  <input
                    type="text"
                    value={logoUrl}
                    onChange={(e) => onChangeStoreMeta(storeName, e.target.value)}
                    placeholder="https://..."
                    className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm"
                  />
                </div>
              </div>

              <div>
                <label className="block text-xs font-medium text-slate-700 mb-2">
                  Couleur principale (--brand-primary)
                </label>
                <div className="flex flex-wrap items-center gap-2 mb-3">
                  {PRESET_COLORS.map((hex) => (
                    <button
                      key={hex}
                      type="button"
                      onClick={() =>
                        onChangeSchema({
                          ...schema,
                          theme: {
                            ...schema.theme,
                            brand_primary: hex,
                            brand_on_primary: computeContrastYIQ(hex),
                          },
                        })
                      }
                      style={{ backgroundColor: hex }}
                      className={`h-9 w-9 rounded-full border-2 transition ${
                        brandPrimary.toUpperCase() === hex
                          ? 'border-slate-900 scale-110'
                          : 'border-white shadow-xs'
                      }`}
                      aria-label={`Couleur ${hex}`}
                    />
                  ))}
                </div>
                <div className="flex items-center gap-2">
                  <input
                    type="color"
                    value={brandPrimary}
                    onChange={(e) => {
                      const hex = e.target.value.toUpperCase();
                      onChangeSchema({
                        ...schema,
                        theme: {
                          ...schema.theme,
                          brand_primary: hex,
                          brand_on_primary: computeContrastYIQ(hex),
                        },
                      });
                    }}
                    className="h-11 w-14 rounded-lg border border-slate-300 p-1 bg-white cursor-pointer"
                  />
                  <input
                    type="text"
                    value={brandPrimary}
                    onChange={(e) =>
                      onChangeSchema({
                        ...schema,
                        theme: { ...schema.theme, brand_primary: e.target.value },
                      })
                    }
                    className="w-36 min-h-11 rounded-xl border border-slate-300 px-3 text-sm font-mono uppercase"
                  />
                  <div
                    style={{ backgroundColor: brandPrimary, color: contrastPreview }}
                    className="flex-1 min-h-11 rounded-xl px-3 flex items-center justify-center text-xs font-semibold"
                  >
                    Aperçu bouton CTA ({contrastPreview})
                  </div>
                </div>
              </div>

              <div>
                <label className="block text-xs font-medium text-slate-700 mb-1">
                  Couleur de fond (--brand-surface)
                </label>
                <div className="flex items-center gap-2">
                  <input
                    type="color"
                    value={brandSurface}
                    onChange={(e) =>
                      onChangeSchema({
                        ...schema,
                        theme: { ...schema.theme, brand_surface: e.target.value.toUpperCase() },
                      })
                    }
                    className="h-11 w-14 rounded-lg border border-slate-300 p-1 bg-white cursor-pointer"
                  />
                  <input
                    type="text"
                    value={brandSurface}
                    onChange={(e) =>
                      onChangeSchema({
                        ...schema,
                        theme: { ...schema.theme, brand_surface: e.target.value },
                      })
                    }
                    className="w-36 min-h-11 rounded-xl border border-slate-300 px-3 text-sm font-mono uppercase"
                  />
                </div>
              </div>
            </div>
          )}

          {/* TAB 4: PIXELS / LIVRAISON */}
          {activeTab === 'pixels' && (
            <div className="space-y-4">
              {codBlock && (
                <div className="rounded-2xl border border-slate-200 bg-white p-4 space-y-3">
                  <h3 className="text-sm font-semibold text-slate-900">
                    Formulaire COD (58 Wilayas)
                  </h3>
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    <div>
                      <label className="block text-xs font-medium text-slate-700 mb-1">
                        Titre du formulaire
                      </label>
                      <input
                        type="text"
                        value={codBlock.props.title}
                        onChange={(e) =>
                          updateBlock('cod_form', (p: CODFormBlockProps) => ({
                            ...p,
                            title: e.target.value,
                          }))
                        }
                        className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm"
                      />
                    </div>
                    <div>
                      <label className="block text-xs font-medium text-slate-700 mb-1">
                        Libellé bouton confirmation
                      </label>
                      <input
                        type="text"
                        value={codBlock.props.submit_label}
                        onChange={(e) =>
                          updateBlock('cod_form', (p: CODFormBlockProps) => ({
                            ...p,
                            submit_label: e.target.value,
                          }))
                        }
                        className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm"
                      />
                    </div>
                  </div>

                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    <div>
                      <label className="block text-xs font-medium text-slate-700 mb-1">
                        Prix unitaire (DZD)
                      </label>
                      <input
                        type="number"
                        min={0}
                        value={codBlock.props.unit_price_dzd}
                        onChange={(e) =>
                          updateBlock('cod_form', (p: CODFormBlockProps) => ({
                            ...p,
                            unit_price_dzd: Math.max(0, Number.parseInt(e.target.value, 10) || 0),
                          }))
                        }
                        className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm"
                      />
                    </div>
                    <div>
                      <label className="block text-xs font-medium text-slate-700 mb-1">
                        Variantes (séparées par virgule)
                      </label>
                      <input
                        type="text"
                        value={(codBlock.props.variants ?? []).join(', ')}
                        onChange={(e) =>
                          updateBlock('cod_form', (p: CODFormBlockProps) => ({
                            ...p,
                            variants: e.target.value
                              .split(',')
                              .map((v) => v.trim())
                              .filter(Boolean),
                          }))
                        }
                        placeholder="Noir, Blanc, Bleu"
                        className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm"
                      />
                    </div>
                  </div>

                  <div className="flex flex-wrap gap-5 pt-1">
                    <label className="inline-flex items-center gap-2 text-xs font-medium text-slate-700">
                      <input
                        type="checkbox"
                        checked={codBlock.props.enable_stop_desk}
                        onChange={(e) =>
                          updateBlock('cod_form', (p: CODFormBlockProps) => ({
                            ...p,
                            enable_stop_desk: e.target.checked,
                          }))
                        }
                        className="h-4 w-4 rounded border-slate-300"
                      />
                      Activer livraison Stop Desk (Bureau)
                    </label>
                    <label className="inline-flex items-center gap-2 text-xs font-medium text-slate-700">
                      <input
                        type="checkbox"
                        checked={codBlock.props.show_quantity}
                        onChange={(e) =>
                          updateBlock('cod_form', (p: CODFormBlockProps) => ({
                            ...p,
                            show_quantity: e.target.checked,
                          }))
                        }
                        className="h-4 w-4 rounded border-slate-300"
                      />
                      Afficher sélecteur de quantité
                    </label>
                  </div>
                </div>
              )}

              {/* Store Pixels & Yalidine Secrets */}
              <div className="rounded-2xl border border-slate-200 bg-white p-4 space-y-4">
                <div>
                  <h3 className="text-sm font-semibold text-slate-900">
                    Pixels Tracking (Meta CAPI / TikTok) &amp; Yalidine
                  </h3>
                  <p className="text-xs text-slate-500">
                    Vos tokens API sont chiffrés en AES-256-GCM côté serveur et ne sont jamais
                    réaffichés.
                  </p>
                </div>

                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                  <div>
                    <label className="block text-xs font-medium text-slate-700 mb-1">
                      Meta Pixel ID
                    </label>
                    <input
                      type="text"
                      value={metaPixelId}
                      onChange={(e) => setMetaPixelId(e.target.value)}
                      placeholder="123456789012345"
                      className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm font-mono"
                    />
                  </div>
                  <div>
                    <label className="block text-xs font-medium text-slate-700 mb-1">
                      Meta CAPI Access Token{' '}
                      {integrations?.has_meta_capi_token && (
                        <span className="text-emerald-600">(configuré)</span>
                      )}
                    </label>
                    <input
                      type="password"
                      value={metaCapiToken}
                      onChange={(e) => setMetaCapiToken(e.target.value)}
                      placeholder={
                        integrations?.has_meta_capi_token ? '•••••••• (laisser vide pour garder)' : 'EAAG...'
                      }
                      className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm"
                    />
                  </div>
                </div>

                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                  <div>
                    <label className="block text-xs font-medium text-slate-700 mb-1">
                      TikTok Pixel ID
                    </label>
                    <input
                      type="text"
                      value={tiktokPixelId}
                      onChange={(e) => setTiktokPixelId(e.target.value)}
                      placeholder="CXXXXXXXXXXXXX"
                      className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm font-mono"
                    />
                  </div>
                  <div>
                    <label className="block text-xs font-medium text-slate-700 mb-1">
                      TikTok Events API Token{' '}
                      {integrations?.has_tiktok_access_token && (
                        <span className="text-emerald-600">(configuré)</span>
                      )}
                    </label>
                    <input
                      type="password"
                      value={tiktokToken}
                      onChange={(e) => setTiktokToken(e.target.value)}
                      placeholder={
                        integrations?.has_tiktok_access_token
                          ? '•••••••• (laisser vide pour garder)'
                          : 'Token TikTok'
                      }
                      className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm"
                    />
                  </div>
                </div>

                <div className="border-t border-slate-100 pt-3 grid grid-cols-1 sm:grid-cols-3 gap-3">
                  <div>
                    <label className="block text-xs font-medium text-slate-700 mb-1">
                      Yalidine API ID{' '}
                      {integrations?.has_yalidine_credentials && (
                        <span className="text-emerald-600">(OK)</span>
                      )}
                    </label>
                    <input
                      type="password"
                      value={yalidineApiId}
                      onChange={(e) => setYalidineApiId(e.target.value)}
                      placeholder={integrations?.has_yalidine_credentials ? '••••••••' : 'API ID'}
                      className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm"
                    />
                  </div>
                  <div>
                    <label className="block text-xs font-medium text-slate-700 mb-1">
                      Yalidine API Token
                    </label>
                    <input
                      type="password"
                      value={yalidineApiToken}
                      onChange={(e) => setYalidineApiToken(e.target.value)}
                      placeholder={integrations?.has_yalidine_credentials ? '••••••••' : 'API Token'}
                      className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm"
                    />
                  </div>
                  <div>
                    <label className="block text-xs font-medium text-slate-700 mb-1">
                      Wilaya de départ (1-58)
                    </label>
                    <input
                      type="number"
                      min={1}
                      max={58}
                      value={yalidineFromWilaya}
                      onChange={(e) => setYalidineFromWilaya(e.target.value)}
                      className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm"
                    />
                  </div>
                </div>

                <div>
                  <label className="block text-xs font-medium text-slate-700 mb-1">
                    WhatsApp boutique (confirmation page Merci)
                  </label>
                  <input
                    type="tel"
                    value={whatsappPhone}
                    onChange={(e) => setWhatsappPhone(e.target.value)}
                    placeholder="0550123456"
                    className="w-full min-h-10 rounded-xl border border-slate-300 px-3 text-sm"
                  />
                </div>

                <button
                  type="button"
                  disabled={savingIntegrations}
                  onClick={handleSaveIntegrations}
                  className="min-h-11 inline-flex items-center justify-center gap-2 rounded-xl bg-slate-900 px-4 text-xs sm:text-sm font-semibold text-white hover:bg-slate-800 disabled:opacity-60"
                >
                  {savingIntegrations ? (
                    <Loader2 className="h-4 w-4 animate-spin" />
                  ) : (
                    <Save className="h-4 w-4" />
                  )}
                  Enregistrer Pixels &amp; Yalidine
                </button>
              </div>
            </div>
          )}
        </div>

        {/* Right Column: Sticky Mobile 390x844 Iframe Preview */}
        <div
          className={`lg:col-span-5 lg:sticky lg:top-20 ${
            mobilePane === 'editor' ? 'hidden lg:block' : 'block'
          }`}
        >
          <LivePreviewFrame storeName={storeName} logoUrl={logoUrl} schema={schema} />
        </div>
      </div>
    </div>
  );
}
