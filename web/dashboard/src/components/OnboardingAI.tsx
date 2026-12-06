import { useEffect, useRef, useState, type ChangeEvent, type FormEvent } from 'react';
import {
  Sparkles,
  UploadCloud,
  CheckCircle2,
  AlertCircle,
  Loader2,
  Image as ImageIcon,
  Trash2,
  Languages,
} from 'lucide-react';
import { api, ApiError } from '../lib/api';
import { formatBytes, formatDZD } from '../lib/format';
import { compressAndUploadProductImage } from '../lib/imageUpload';
import type { AILanguage, UploadedImagePair } from '../types/dashboard';
import type { PageSchema } from '../types/sdui';

interface OnboardingAIProps {
  creditsRemaining?: number;
  onGenerated: (schema: PageSchema, creditsRemaining: number) => void;
}

const LANGUAGE_OPTIONS: ReadonlyArray<{
  value: AILanguage;
  label: string;
  hint: string;
}> = [
  { value: 'darija', label: 'Darija', hint: 'الدارجة الجزائرية (Conversion max)' },
  { value: 'ar', label: 'AR', hint: 'العربية الفصحى (RTL)' },
  { value: 'fr', label: 'FR', hint: 'Français Algérie (LTR)' },
];

export function OnboardingAI({ creditsRemaining, onGenerated }: OnboardingAIProps) {
  const [productName, setProductName] = useState('');
  const [priceDZD, setPriceDZD] = useState('4500');
  const [compareAtPriceDZD, setCompareAtPriceDZD] = useState('6200');
  const [language, setLanguage] = useState<AILanguage>('darija');
  const [description, setDescription] = useState('');
  const [sellingPointsRaw, setSellingPointsRaw] = useState('');
  const [variantsRaw, setVariantsRaw] = useState('');
  const [brandPrimary, setBrandPrimary] = useState('#0F172A');

  const [uploads, setUploads] = useState<UploadedImagePair[]>([]);
  const [uploadStage, setUploadStage] = useState<'idle' | 'compressing' | 'uploading'>('idle');
  const [uploadError, setUploadError] = useState<string | null>(null);

  const [generating, setGenerating] = useState(false);
  const [generateError, setGenerateError] = useState<string | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    return () => {
      for (const item of uploads) {
        URL.revokeObjectURL(item.previewObjectUrl);
      }
    };
  }, [uploads]);

  async function handleFilesSelected(e: ChangeEvent<HTMLInputElement>) {
    const files = Array.from(e.target.files ?? []);
    if (files.length === 0) return;

    setUploadError(null);
    const created: UploadedImagePair[] = [];

    try {
      for (const file of files.slice(0, 4)) {
        if (!file.type.startsWith('image/')) {
          throw new Error(`"${file.name}" n'est pas une image valide.`);
        }
        const pair = await compressAndUploadProductImage(file, (stage) => {
          setUploadStage(stage);
        });
        created.push(pair);
      }
      setUploads((prev) => [...prev, ...created].slice(0, 6));
    } catch (err) {
      const msg =
        err instanceof ApiError
          ? err.message
          : err instanceof Error
            ? err.message
            : "Échec de la compression ou de l'upload R2.";
      setUploadError(msg);
    } finally {
      setUploadStage('idle');
      if (fileInputRef.current) {
        fileInputRef.current.value = '';
      }
    }
  }

  function removeUpload(index: number) {
    setUploads((prev) => {
      const target = prev[index];
      if (target) {
        URL.revokeObjectURL(target.previewObjectUrl);
      }
      return prev.filter((_, i) => i !== index);
    });
  }

  async function handleGenerate(e: FormEvent) {
    e.preventDefault();
    setGenerateError(null);

    const parsedPrice = Number.parseInt(priceDZD, 10);
    if (!Number.isFinite(parsedPrice) || parsedPrice <= 0) {
      setGenerateError('Veuillez saisir un prix valide en DZD.');
      return;
    }

    const parsedCompare = Number.parseInt(compareAtPriceDZD, 10);
    const sellingPoints = sellingPointsRaw
      .split('\n')
      .map((s) => s.trim())
      .filter(Boolean);
    const variants = variantsRaw
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean);

    setGenerating(true);
    try {
      const res = await api.generatePageWithAI({
        product_name: productName.trim(),
        product_description:
          description.trim() ||
          `Produit ${productName.trim()} disponible avec livraison 58 wilayas et paiement à la livraison (COD).`,
        price_dzd: parsedPrice,
        compare_at_price_dzd:
          Number.isFinite(parsedCompare) && parsedCompare > parsedPrice ? parsedCompare : undefined,
        language,
        image_url: uploads[0]?.fullUrl,
        brand_primary: brandPrimary,
        selling_points: sellingPoints.length > 0 ? sellingPoints : undefined,
        variants: variants.length > 0 ? variants : undefined,
      });

      onGenerated(res.schema, res.credits_remaining);
    } catch (err) {
      if (err instanceof ApiError) {
        if (err.status === 402) {
          setGenerateError("Crédits IA épuisés. Rechargez votre forfait pour générer d'autres pages.");
        } else {
          setGenerateError(err.message);
        }
      } else {
        setGenerateError('Impossible de contacter le générateur IA.');
      }
    } finally {
      setGenerating(false);
    }
  }

  return (
    <div className="mx-auto max-w-3xl space-y-5">
      <div className="rounded-2xl bg-gradient-to-br from-slate-900 to-slate-800 p-5 text-white shadow-sm">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div>
            <div className="inline-flex items-center gap-1.5 rounded-full bg-white/10 px-2.5 py-1 text-xs font-medium text-emerald-300 mb-2">
              <Sparkles className="h-3.5 w-3.5" />
              Générateur IA COD Algérie
            </div>
            <h2 className="text-lg sm:text-xl font-bold">
              Créez votre page de vente en 30 secondes
            </h2>
            <p className="text-xs sm:text-sm text-slate-300 mt-1">
              Ajoutez vos photos (compressées automatiquement en WebP 1080px + 480px vers R2),
              choisissez la langue et laissez l&apos;IA générer vos textes, packs et avis clients.
            </p>
          </div>
          {typeof creditsRemaining === 'number' && (
            <div className="rounded-xl bg-white/10 px-3.5 py-2 text-end">
              <div className="text-[11px] uppercase tracking-wider text-slate-300">Crédits IA</div>
              <div className="text-lg font-bold text-white">{creditsRemaining}</div>
            </div>
          )}
        </div>
      </div>

      <form onSubmit={handleGenerate} className="space-y-5">
        {/* Step 1: Photos WebP -> R2 */}
        <section className="rounded-2xl border border-slate-200 bg-white p-4 sm:p-5 shadow-xs space-y-3">
          <div className="flex items-center justify-between">
            <div>
              <h3 className="text-sm font-semibold text-slate-900">
                1. Photos produit (WebP auto + Upload direct R2)
              </h3>
              <p className="text-xs text-slate-500">
                Compression navigateur : <span className="font-medium">full 1080px</span> (&le; 400 Ko) +{' '}
                <span className="font-medium">thumb 480px</span>
              </p>
            </div>
            <span className="text-xs text-slate-400">{uploads.length}/6</span>
          </div>

          <input
            ref={fileInputRef}
            type="file"
            accept="image/*"
            multiple
            onChange={handleFilesSelected}
            className="hidden"
          />

          <button
            type="button"
            disabled={uploadStage !== 'idle'}
            onClick={() => fileInputRef.current?.click()}
            className="w-full min-h-28 rounded-xl border-2 border-dashed border-slate-300 hover:border-slate-900 bg-slate-50/70 hover:bg-slate-50 p-4 flex flex-col items-center justify-center gap-2 transition disabled:opacity-60"
          >
            {uploadStage === 'idle' ? (
              <>
                <UploadCloud className="h-7 w-7 text-slate-500" />
                <span className="text-sm font-medium text-slate-700">
                  Touchez pour sélectionner ou prendre une photo
                </span>
                <span className="text-xs text-slate-500">
                  JPG, PNG, HEIC convertis automatiquement en WebP avant envoi
                </span>
              </>
            ) : (
              <>
                <Loader2 className="h-6 w-6 animate-spin text-slate-900" />
                <span className="text-sm font-medium text-slate-900">
                  {uploadStage === 'compressing'
                    ? 'Compression WebP (1080px + 480px)...'
                    : 'Upload direct vers Cloudflare R2...'}
                </span>
              </>
            )}
          </button>

          {uploadError && (
            <div className="flex items-start gap-2 rounded-xl border border-red-200 bg-red-50 p-3 text-xs text-red-700">
              <AlertCircle className="h-4 w-4 shrink-0 mt-0.5" />
              <span>{uploadError}</span>
            </div>
          )}

          {uploads.length > 0 && (
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 pt-1">
              {uploads.map((item, idx) => (
                <div
                  key={item.fullUrl + idx}
                  className="flex items-center gap-3 rounded-xl border border-slate-200 bg-slate-50 p-2.5"
                >
                  <img
                    src={item.previewObjectUrl}
                    alt={`Produit ${idx + 1}`}
                    className="h-14 w-14 rounded-lg object-cover border border-slate-200 bg-white shrink-0"
                  />
                  <div className="min-w-0 flex-1 text-xs">
                    <div className="flex items-center gap-1 font-medium text-emerald-700">
                      <CheckCircle2 className="h-3.5 w-3.5 shrink-0" />
                      <span>{idx === 0 ? 'Photo principale (Hero)' : `Photo #${idx + 1}`}</span>
                    </div>
                    <div className="text-slate-500 mt-0.5">
                      Orig: {formatBytes(item.originalBytes)} &rarr; full:{' '}
                      <span className="font-medium text-slate-700">{formatBytes(item.fullBytes)}</span>{' '}
                      / thumb: {formatBytes(item.thumbBytes)}
                    </div>
                  </div>
                  <button
                    type="button"
                    onClick={() => removeUpload(idx)}
                    aria-label="Supprimer la photo"
                    className="p-2 text-slate-400 hover:text-red-600 rounded-lg"
                  >
                    <Trash2 className="h-4 w-4" />
                  </button>
                </div>
              ))}
            </div>
          )}
        </section>

        {/* Step 2: Product Info & Language */}
        <section className="rounded-2xl border border-slate-200 bg-white p-4 sm:p-5 shadow-xs space-y-4">
          <h3 className="text-sm font-semibold text-slate-900">
            2. Informations produit &amp; langue de vente
          </h3>

          <div>
            <label className="block text-xs font-medium text-slate-700 mb-1">
              Nom du produit *
            </label>
            <input
              type="text"
              required
              maxLength={140}
              value={productName}
              onChange={(e) => setProductName(e.target.value)}
              placeholder="Ex: Montre Connectée Ultra Waterproof + 2 Bracelets"
              className="w-full min-h-11 rounded-xl border border-slate-300 px-3.5 text-sm focus:border-slate-900 focus:outline-none"
            />
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <label className="block text-xs font-medium text-slate-700 mb-1">
                Prix de vente (DZD) *
              </label>
              <input
                type="number"
                required
                min={100}
                step={50}
                value={priceDZD}
                onChange={(e) => setPriceDZD(e.target.value)}
                className="w-full min-h-11 rounded-xl border border-slate-300 px-3.5 text-sm focus:border-slate-900 focus:outline-none"
              />
              {Number(priceDZD) > 0 && (
                <p className="text-[11px] text-slate-500 mt-1">{formatDZD(Number(priceDZD))}</p>
              )}
            </div>

            <div>
              <label className="block text-xs font-medium text-slate-700 mb-1">
                Prix barré avant promo (DZD)
              </label>
              <input
                type="number"
                min={0}
                step={50}
                value={compareAtPriceDZD}
                onChange={(e) => setCompareAtPriceDZD(e.target.value)}
                placeholder="Ex: 6200"
                className="w-full min-h-11 rounded-xl border border-slate-300 px-3.5 text-sm focus:border-slate-900 focus:outline-none"
              />
            </div>
          </div>

          <div>
            <label className="flex items-center gap-1.5 text-xs font-medium text-slate-700 mb-2">
              <Languages className="h-3.5 w-3.5" />
              Langue de rédaction IA *
            </label>
            <div className="grid grid-cols-3 gap-2">
              {LANGUAGE_OPTIONS.map((opt) => {
                const active = language === opt.value;
                return (
                  <button
                    key={opt.value}
                    type="button"
                    onClick={() => setLanguage(opt.value)}
                    className={`min-h-14 rounded-xl border p-2.5 text-start transition ${
                      active
                        ? 'border-slate-900 bg-slate-900 text-white shadow-xs'
                        : 'border-slate-200 bg-slate-50 text-slate-800 hover:border-slate-400'
                    }`}
                  >
                    <div className="text-sm font-bold">{opt.label}</div>
                    <div
                      className={`text-[11px] leading-tight mt-0.5 ${
                        active ? 'text-slate-300' : 'text-slate-500'
                      }`}
                    >
                      {opt.hint}
                    </div>
                  </button>
                );
              })}
            </div>
          </div>

          <div>
            <label className="block text-xs font-medium text-slate-700 mb-1">
              Description rapide du produit
            </label>
            <textarea
              rows={3}
              value={description}
              onChange={(e) => setDescription(e.target.value)}
              placeholder="Décrivez les caractéristiques principales, la garantie, ce qui est inclus dans la boîte..."
              className="w-full rounded-xl border border-slate-300 p-3 text-sm focus:border-slate-900 focus:outline-none"
            />
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <label className="block text-xs font-medium text-slate-700 mb-1">
                Points forts (1 par ligne, optionnel)
              </label>
              <textarea
                rows={3}
                value={sellingPointsRaw}
                onChange={(e) => setSellingPointsRaw(e.target.value)}
                placeholder={'Étanche IP68\nAutonomie 7 jours\nLivraison 58 wilayas'}
                className="w-full rounded-xl border border-slate-300 p-3 text-sm focus:border-slate-900 focus:outline-none"
              />
            </div>

            <div className="space-y-3">
              <div>
                <label className="block text-xs font-medium text-slate-700 mb-1">
                  Variantes (séparées par virgule)
                </label>
                <input
                  type="text"
                  value={variantsRaw}
                  onChange={(e) => setVariantsRaw(e.target.value)}
                  placeholder="Noir, Argent, Or"
                  className="w-full min-h-11 rounded-xl border border-slate-300 px-3 text-sm focus:border-slate-900 focus:outline-none"
                />
              </div>

              <div>
                <label className="block text-xs font-medium text-slate-700 mb-1">
                  Couleur principale de la marque
                </label>
                <div className="flex items-center gap-2">
                  <input
                    type="color"
                    value={brandPrimary}
                    onChange={(e) => setBrandPrimary(e.target.value)}
                    className="h-11 w-14 rounded-lg border border-slate-300 cursor-pointer p-1 bg-white"
                  />
                  <input
                    type="text"
                    value={brandPrimary}
                    onChange={(e) => setBrandPrimary(e.target.value)}
                    className="flex-1 min-h-11 rounded-xl border border-slate-300 px-3 text-sm font-mono uppercase focus:border-slate-900 focus:outline-none"
                  />
                </div>
              </div>
            </div>
          </div>
        </section>

        {generateError && (
          <div className="flex items-start gap-2 rounded-xl border border-red-200 bg-red-50 p-3.5 text-sm text-red-700">
            <AlertCircle className="h-4 w-4 shrink-0 mt-0.5" />
            <span>{generateError}</span>
          </div>
        )}

        <div className="flex flex-col sm:flex-row items-stretch sm:items-center justify-between gap-3">
          <div className="flex items-center gap-2 text-xs text-slate-500">
            <ImageIcon className="h-4 w-4" />
            <span>
              {uploads.length > 0
                ? `${uploads.length} photo(s) WebP prête(s) sur R2`
                : 'Aucune photo uploadée (image par défaut utilisée)'}
            </span>
          </div>

          <button
            type="submit"
            disabled={generating || uploadStage !== 'idle'}
            className="min-h-12 inline-flex items-center justify-center gap-2 rounded-xl bg-slate-900 px-6 text-sm font-semibold text-white hover:bg-slate-800 disabled:opacity-60 transition shadow-sm"
          >
            {generating ? (
              <>
                <Loader2 className="h-4 w-4 animate-spin" />
                Génération IA en cours...
              </>
            ) : (
              <>
                <Sparkles className="h-4 w-4" />
                Générer ma page de vente
              </>
            )}
          </button>
        </div>
      </form>
    </div>
  );
}
