import { useEffect, useRef, useState } from 'react';
import { AlertTriangle, Loader2, RefreshCw, Smartphone } from 'lucide-react';
import { api, ApiError } from '../lib/api';
import type { PageSchema } from '../types/sdui';

interface LivePreviewFrameProps {
  storeName: string;
  logoUrl: string;
  schema: PageSchema;
}

const PREVIEW_DEBOUNCE_MS = 150;

export function LivePreviewFrame({ storeName, logoUrl, schema }: LivePreviewFrameProps) {
  const [html, setHtml] = useState<string>('');
  const [loading, setLoading] = useState<boolean>(true);
  const [error, setError] = useState<string | null>(null);
  const [renderVersion, setRenderVersion] = useState<number>(0);
  const abortRef = useRef<AbortController | null>(null);

  useEffect(() => {
    const timer = window.setTimeout(() => {
      abortRef.current?.abort();
      const controller = new AbortController();
      abortRef.current = controller;

      setLoading(true);
      setError(null);

      api
        .renderPreviewHTML(
          {
            store_name: storeName || 'Ma Boutique',
            logo_url: logoUrl || undefined,
            sdui_schema: schema,
          },
          controller.signal,
        )
        .then((rendered) => {
          if (!controller.signal.aborted) {
            setHtml(rendered);
            setLoading(false);
          }
        })
        .catch((err: unknown) => {
          if (controller.signal.aborted) return;
          const message =
            err instanceof ApiError
              ? err.message
              : err instanceof Error
                ? err.message
                : "Erreur lors du rendu de l'aperçu";
          setError(message);
          setLoading(false);
        });
    }, PREVIEW_DEBOUNCE_MS);

    return () => {
      window.clearTimeout(timer);
    };
  }, [storeName, logoUrl, schema, renderVersion]);

  useEffect(() => {
    return () => {
      abortRef.current?.abort();
    };
  }, []);

  return (
    <div className="flex flex-col items-center">
      <div className="w-full max-w-[414px] flex items-center justify-between mb-2.5 px-1">
        <div className="flex items-center gap-1.5 text-xs font-medium text-slate-600">
          <Smartphone className="h-4 w-4 text-slate-500" />
          <span>Aperçu Mobile Live (390&times;844)</span>
        </div>
        <div className="flex items-center gap-2">
          {loading && (
            <span className="inline-flex items-center gap-1 text-[11px] text-slate-500">
              <Loader2 className="h-3 w-3 animate-spin" />
              Rendu SSR...
            </span>
          )}
          <button
            type="button"
            onClick={() => setRenderVersion((v) => v + 1)}
            className="inline-flex items-center gap-1 rounded-lg border border-slate-200 bg-white px-2.5 py-1 text-xs font-medium text-slate-700 hover:bg-slate-50"
          >
            <RefreshCw className="h-3 w-3" />
            Actualiser
          </button>
        </div>
      </div>

      {error && (
        <div className="w-full max-w-[414px] mb-3 flex items-start gap-2 rounded-xl border border-amber-200 bg-amber-50 p-3 text-xs text-amber-800">
          <AlertTriangle className="h-4 w-4 shrink-0 mt-0.5" />
          <span>{error}</span>
        </div>
      )}

      {/* Mobile device frame (exact 390x844 viewport inside) */}
      <div className="rounded-[2.25rem] border-[10px] border-slate-900 bg-slate-900 shadow-xl overflow-hidden max-w-full">
        <div className="mx-auto h-4 w-28 rounded-b-xl bg-slate-900" />
        <div className="bg-white overflow-hidden rounded-[1.5rem] w-[390px] max-w-[calc(100vw-2.5rem)] h-[844px] max-h-[78vh] lg:max-h-[844px]">
          <iframe
            title="Aperçu mobile Storefront SSR"
            srcDoc={html}
            sandbox="allow-scripts allow-forms"
            className="w-full h-full border-0 bg-white"
          />
        </div>
      </div>
    </div>
  );
}
