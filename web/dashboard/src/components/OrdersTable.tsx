import { useCallback, useEffect, useMemo, useState } from 'react';
import {
  Phone,
  Truck,
  Download,
  RefreshCw,
  Search,
  ShieldAlert,
  CheckCircle2,
  XCircle,
  Ban,
  Loader2,
  AlertCircle,
} from 'lucide-react';
import { api, ApiError } from '../lib/api';
import { formatDateTimeDZ, formatDZD } from '../lib/format';
import type { OrderRecord, OrderStatus } from '../types/dashboard';

const STATUS_LABELS: Record<OrderStatus, string> = {
  new: 'Nouvelle',
  confirmed: 'Confirmée',
  shipped: 'Expédiée',
  delivered: 'Livrée',
  returned: 'Retournée',
  cancelled: 'Annulée',
  fake: 'Fausse',
};

const STATUS_BADGE_CLASSES: Record<OrderStatus, string> = {
  new: 'bg-sky-100 text-sky-800',
  confirmed: 'bg-emerald-100 text-emerald-800',
  shipped: 'bg-indigo-100 text-indigo-800',
  delivered: 'bg-green-100 text-green-800',
  returned: 'bg-orange-100 text-orange-800',
  cancelled: 'bg-slate-200 text-slate-700',
  fake: 'bg-red-100 text-red-800',
};

const FILTER_TABS: ReadonlyArray<{ value: OrderStatus | 'all'; label: string }> = [
  { value: 'all', label: 'Toutes' },
  { value: 'new', label: 'Nouvelles' },
  { value: 'confirmed', label: 'Confirmées' },
  { value: 'shipped', label: 'Expédiées' },
  { value: 'cancelled', label: 'Annulées' },
  { value: 'fake', label: 'Fausses' },
];

function RiskScoreBadge({ score, factors }: { score: number; factors: string[] }) {
  const tone =
    score >= 70
      ? 'bg-red-100 text-red-800 border-red-200'
      : score >= 30
        ? 'bg-amber-100 text-amber-800 border-amber-200'
        : 'bg-emerald-50 text-emerald-700 border-emerald-200';
  const label = score >= 70 ? 'Risque élevé' : score >= 30 ? 'Risque moyen' : 'Fiable';

  return (
    <span
      title={factors.length > 0 ? `Facteurs: ${factors.join(', ')}` : `Score de risque: ${score}/100`}
      className={`inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-[11px] font-semibold ${tone}`}
    >
      <ShieldAlert className="h-3 w-3 shrink-0" />
      <span>
        {score}/100 • {label}
      </span>
    </span>
  );
}

export function OrdersTable() {
  const [orders, setOrders] = useState<OrderRecord[]>([]);
  const [statusFilter, setStatusFilter] = useState<OrderStatus | 'all'>('all');
  const [search, setSearch] = useState('');
  const [csvFormat, setCsvFormat] = useState<'zr_express' | 'maystro'>('zr_express');
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [busyOrderId, setBusyOrderId] = useState<string | null>(null);
  const [yalidineQueuedIds, setYalidineQueuedIds] = useState<Record<string, boolean>>({});
  const [feedback, setFeedback] = useState<{ kind: 'success' | 'error'; text: string } | null>(null);

  const loadOrders = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const res = await api.listOrders(statusFilter);
      setOrders(res.orders ?? []);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : 'Impossible de charger les commandes.');
    } finally {
      setLoading(false);
    }
  }, [statusFilter]);

  useEffect(() => {
    void loadOrders();
  }, [loadOrders]);

  const filteredOrders = useMemo(() => {
    const q = search.trim().toLowerCase();
    if (!q) return orders;
    return orders.filter(
      (o) =>
        o.order_number.toLowerCase().includes(q) ||
        o.customer_name.toLowerCase().includes(q) ||
        o.customer_phone.toLowerCase().includes(q) ||
        o.wilaya_name.toLowerCase().includes(q) ||
        o.commune.toLowerCase().includes(q),
    );
  }, [orders, search]);

  function showFeedback(kind: 'success' | 'error', text: string) {
    setFeedback({ kind, text });
    window.setTimeout(() => {
      setFeedback((prev) => (prev?.text === text ? null : prev));
    }, 4000);
  }

  async function handleStatusChange(orderId: string, nextStatus: OrderStatus) {
    setBusyOrderId(orderId);
    try {
      const updated = await api.updateOrderStatus(orderId, nextStatus);
      setOrders((prev) => prev.map((o) => (o.id === orderId ? updated : o)));
      showFeedback('success', `Statut mis à jour : ${STATUS_LABELS[nextStatus]}.`);
    } catch (err) {
      showFeedback(
        'error',
        err instanceof ApiError ? err.message : 'Échec du changement de statut.',
      );
    } finally {
      setBusyOrderId(null);
    }
  }

  async function handleExportYalidine(orderId: string) {
    setBusyOrderId(orderId);
    try {
      await api.exportOrderToYalidine(orderId);
      setYalidineQueuedIds((prev) => ({ ...prev, [orderId]: true }));
      showFeedback('success', 'Colis envoyé vers Yalidine (traitement asynchrone en cours).');
    } catch (err) {
      showFeedback(
        'error',
        err instanceof ApiError ? err.message : "Échec de l'export vers Yalidine.",
      );
    } finally {
      setBusyOrderId(null);
    }
  }

  function handleCSVDownload() {
    const url = api.getOrdersCSVExportUrl(csvFormat, statusFilter);
    window.location.assign(url);
  }

  return (
    <div className="space-y-4">
      {/* Header & CSV Export Toolbar */}
      <div className="rounded-2xl border border-slate-200 bg-white p-4 shadow-xs space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 className="text-base sm:text-lg font-bold text-slate-900">
              Commandes COD ({filteredOrders.length})
            </h2>
            <p className="text-xs text-slate-500">
              Appelez vos clients en 1 clic, filtrez les fausses commandes et expédiez vers Yalidine.
            </p>
          </div>

          <div className="flex flex-wrap items-center gap-2 w-full sm:w-auto">
            <select
              aria-label="Format CSV transporteur"
              value={csvFormat}
              onChange={(e) => setCsvFormat(e.target.value as 'zr_express' | 'maystro')}
              className="min-h-10 rounded-xl border border-slate-300 bg-white px-3 text-xs font-medium text-slate-700"
            >
              <option value="zr_express">CSV ZR Express</option>
              <option value="maystro">CSV Maystro</option>
            </select>
            <button
              type="button"
              onClick={handleCSVDownload}
              className="flex-1 sm:flex-none min-h-10 inline-flex items-center justify-center gap-1.5 rounded-xl bg-slate-900 px-3.5 text-xs font-semibold text-white hover:bg-slate-800"
            >
              <Download className="h-4 w-4" />
              Export CSV
            </button>
            <button
              type="button"
              onClick={() => void loadOrders()}
              aria-label="Rafraîchir les commandes"
              className="min-h-10 min-w-10 inline-flex items-center justify-center rounded-xl border border-slate-300 bg-white text-slate-700 hover:bg-slate-50"
            >
              <RefreshCw className={`h-4 w-4 ${loading ? 'animate-spin' : ''}`} />
            </button>
          </div>
        </div>

        {/* Search + Status Pills */}
        <div className="flex flex-col sm:flex-row gap-2.5">
          <div className="relative flex-1">
            <Search className="pointer-events-none absolute start-3 top-3 h-4 w-4 text-slate-400" />
            <input
              type="search"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="Rechercher par nom, téléphone (05/06/07), wilaya ou n°..."
              className="w-full min-h-10 rounded-xl border border-slate-300 ps-9 pe-3 text-sm focus:border-slate-900 focus:outline-none"
            />
          </div>
          <div className="flex gap-1.5 overflow-x-auto pb-1 sm:pb-0">
            {FILTER_TABS.map((tab) => {
              const active = statusFilter === tab.value;
              return (
                <button
                  key={tab.value}
                  type="button"
                  onClick={() => setStatusFilter(tab.value)}
                  className={`shrink-0 min-h-10 rounded-xl px-3 text-xs font-medium transition ${
                    active
                      ? 'bg-slate-900 text-white'
                      : 'bg-slate-100 text-slate-700 hover:bg-slate-200'
                  }`}
                >
                  {tab.label}
                </button>
              );
            })}
          </div>
        </div>
      </div>

      {feedback && (
        <div
          className={`flex items-center gap-2 rounded-xl border px-3.5 py-2.5 text-xs sm:text-sm ${
            feedback.kind === 'success'
              ? 'border-emerald-200 bg-emerald-50 text-emerald-800'
              : 'border-red-200 bg-red-50 text-red-700'
          }`}
        >
          {feedback.kind === 'success' ? (
            <CheckCircle2 className="h-4 w-4 shrink-0" />
          ) : (
            <AlertCircle className="h-4 w-4 shrink-0" />
          )}
          <span>{feedback.text}</span>
        </div>
      )}

      {error && (
        <div className="rounded-xl border border-red-200 bg-red-50 p-4 text-sm text-red-700">
          {error}
        </div>
      )}

      {loading && orders.length === 0 ? (
        <div className="rounded-2xl border border-slate-200 bg-white p-10 text-center text-sm text-slate-500 flex flex-col items-center gap-2">
          <Loader2 className="h-5 w-5 animate-spin text-slate-400" />
          Chargement des commandes...
        </div>
      ) : filteredOrders.length === 0 ? (
        <div className="rounded-2xl border border-slate-200 bg-white p-10 text-center text-sm text-slate-500">
          Aucune commande trouvée pour ce filtre.
        </div>
      ) : (
        <>
          {/* Mobile-First Cards (< lg) */}
          <div className="space-y-3 lg:hidden">
            {filteredOrders.map((order) => {
              const isBusy = busyOrderId === order.id;
              const isYalidineQueued = Boolean(yalidineQueuedIds[order.id]);
              return (
                <article
                  key={order.id}
                  className="rounded-2xl border border-slate-200 bg-white p-4 shadow-xs space-y-3"
                >
                  <div className="flex items-start justify-between gap-2">
                    <div>
                      <div className="flex items-center gap-2">
                        <span className="text-xs font-mono font-bold text-slate-900">
                          {order.order_number}
                        </span>
                        <span
                          className={`rounded-full px-2 py-0.5 text-[11px] font-semibold ${STATUS_BADGE_CLASSES[order.status]}`}
                        >
                          {STATUS_LABELS[order.status]}
                        </span>
                      </div>
                      <div className="text-sm font-semibold text-slate-900 mt-1">
                        {order.customer_name}
                      </div>
                      <div className="text-xs text-slate-500">
                        {String(order.wilaya_code).padStart(2, '0')} - {order.wilaya_name} •{' '}
                        {order.commune} ({order.delivery_type === 'stop_desk' ? 'Stop Desk' : 'Domicile'})
                      </div>
                    </div>
                    <div className="text-end shrink-0">
                      <div className="text-sm font-bold text-slate-900">
                        {formatDZD(order.total_dzd)}
                      </div>
                      <div className="text-[11px] text-slate-400">
                        {formatDateTimeDZ(order.created_at)}
                      </div>
                    </div>
                  </div>

                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <RiskScoreBadge score={order.risk_score} factors={order.risk_factors} />
                    <a
                      href={`tel:${order.customer_phone}`}
                      className="min-h-10 inline-flex items-center gap-1.5 rounded-xl bg-emerald-600 px-3 text-xs font-semibold text-white hover:bg-emerald-700"
                    >
                      <Phone className="h-3.5 w-3.5" />
                      {order.customer_phone}
                    </a>
                  </div>

                  {/* Quick Status Buttons */}
                  <div className="grid grid-cols-3 gap-1.5 pt-1">
                    <button
                      type="button"
                      disabled={isBusy || order.status === 'confirmed'}
                      onClick={() => void handleStatusChange(order.id, 'confirmed')}
                      className="min-h-10 inline-flex items-center justify-center gap-1 rounded-xl border border-emerald-200 bg-emerald-50 text-xs font-semibold text-emerald-800 hover:bg-emerald-100 disabled:opacity-50"
                    >
                      <CheckCircle2 className="h-3.5 w-3.5" />
                      Confirmée
                    </button>
                    <button
                      type="button"
                      disabled={isBusy || order.status === 'cancelled'}
                      onClick={() => void handleStatusChange(order.id, 'cancelled')}
                      className="min-h-10 inline-flex items-center justify-center gap-1 rounded-xl border border-slate-200 bg-slate-50 text-xs font-semibold text-slate-700 hover:bg-slate-100 disabled:opacity-50"
                    >
                      <XCircle className="h-3.5 w-3.5" />
                      Annulée
                    </button>
                    <button
                      type="button"
                      disabled={isBusy || order.status === 'fake'}
                      onClick={() => void handleStatusChange(order.id, 'fake')}
                      className="min-h-10 inline-flex items-center justify-center gap-1 rounded-xl border border-red-200 bg-red-50 text-xs font-semibold text-red-700 hover:bg-red-100 disabled:opacity-50"
                    >
                      <Ban className="h-3.5 w-3.5" />
                      Fausse
                    </button>
                  </div>

                  {/* 1-Click Yalidine Export */}
                  <div className="pt-1 border-t border-slate-100">
                    {order.yalidine_tracking_id ? (
                      <div className="inline-flex items-center gap-1.5 rounded-xl bg-indigo-50 px-3 py-2 text-xs font-semibold text-indigo-800 w-full justify-center">
                        <Truck className="h-4 w-4" />
                        Yalidine : {order.yalidine_tracking_id}
                      </div>
                    ) : (
                      <button
                        type="button"
                        disabled={isBusy || isYalidineQueued || order.status === 'fake' || order.status === 'cancelled'}
                        onClick={() => void handleExportYalidine(order.id)}
                        className="w-full min-h-10 inline-flex items-center justify-center gap-1.5 rounded-xl bg-indigo-600 px-3 text-xs font-semibold text-white hover:bg-indigo-700 disabled:opacity-50"
                      >
                        <Truck className="h-4 w-4" />
                        {isYalidineQueued ? 'Envoi Yalidine en cours...' : 'Exporter vers Yalidine'}
                      </button>
                    )}
                  </div>
                </article>
              );
            })}
          </div>

          {/* Desktop Table (>= lg) */}
          <div className="hidden lg:block overflow-x-auto rounded-2xl border border-slate-200 bg-white shadow-xs">
            <table className="w-full text-start border-collapse">
              <thead>
                <tr className="border-b border-slate-200 bg-slate-50 text-[11px] font-semibold uppercase tracking-wider text-slate-500">
                  <th className="py-3 px-4">Commande</th>
                  <th className="py-3 px-4">Client &amp; Téléphone</th>
                  <th className="py-3 px-4">Wilaya / Livraison</th>
                  <th className="py-3 px-4">Total</th>
                  <th className="py-3 px-4">Risque</th>
                  <th className="py-3 px-4">Statut</th>
                  <th className="py-3 px-4 text-end">Actions</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-100 text-sm">
                {filteredOrders.map((order) => {
                  const isBusy = busyOrderId === order.id;
                  const isYalidineQueued = Boolean(yalidineQueuedIds[order.id]);
                  return (
                    <tr key={order.id} className="hover:bg-slate-50/70">
                      <td className="py-3 px-4 align-top">
                        <div className="font-mono text-xs font-bold text-slate-900">
                          {order.order_number}
                        </div>
                        <div className="text-[11px] text-slate-400 mt-0.5">
                          {formatDateTimeDZ(order.created_at)}
                        </div>
                      </td>
                      <td className="py-3 px-4 align-top">
                        <div className="font-medium text-slate-900">{order.customer_name}</div>
                        <a
                          href={`tel:${order.customer_phone}`}
                          className="mt-1 inline-flex items-center gap-1 rounded-lg bg-emerald-50 px-2 py-0.5 text-xs font-semibold text-emerald-700 hover:bg-emerald-100"
                        >
                          <Phone className="h-3 w-3" />
                          {order.customer_phone}
                        </a>
                      </td>
                      <td className="py-3 px-4 align-top">
                        <div className="text-xs font-medium text-slate-800">
                          {String(order.wilaya_code).padStart(2, '0')} - {order.wilaya_name}
                        </div>
                        <div className="text-xs text-slate-500">
                          {order.commune} •{' '}
                          {order.delivery_type === 'stop_desk' ? 'Stop Desk' : 'Domicile'}
                        </div>
                      </td>
                      <td className="py-3 px-4 align-top font-semibold text-slate-900 whitespace-nowrap">
                        {formatDZD(order.total_dzd)}
                      </td>
                      <td className="py-3 px-4 align-top">
                        <RiskScoreBadge score={order.risk_score} factors={order.risk_factors} />
                      </td>
                      <td className="py-3 px-4 align-top">
                        <span
                          className={`inline-flex rounded-full px-2.5 py-0.5 text-xs font-semibold ${STATUS_BADGE_CLASSES[order.status]}`}
                        >
                          {STATUS_LABELS[order.status]}
                        </span>
                      </td>
                      <td className="py-3 px-4 align-top">
                        <div className="flex items-center justify-end gap-1.5">
                          <button
                            type="button"
                            disabled={isBusy || order.status === 'confirmed'}
                            onClick={() => void handleStatusChange(order.id, 'confirmed')}
                            title="Marquer Confirmée"
                            className="rounded-lg border border-emerald-200 bg-emerald-50 px-2 py-1.5 text-xs font-medium text-emerald-800 hover:bg-emerald-100 disabled:opacity-40"
                          >
                            Confirmée
                          </button>
                          <button
                            type="button"
                            disabled={isBusy || order.status === 'cancelled'}
                            onClick={() => void handleStatusChange(order.id, 'cancelled')}
                            title="Marquer Annulée"
                            className="rounded-lg border border-slate-200 bg-slate-50 px-2 py-1.5 text-xs font-medium text-slate-700 hover:bg-slate-100 disabled:opacity-40"
                          >
                            Annulée
                          </button>
                          <button
                            type="button"
                            disabled={isBusy || order.status === 'fake'}
                            onClick={() => void handleStatusChange(order.id, 'fake')}
                            title="Marquer Fausse"
                            className="rounded-lg border border-red-200 bg-red-50 px-2 py-1.5 text-xs font-medium text-red-700 hover:bg-red-100 disabled:opacity-40"
                          >
                            Fausse
                          </button>
                          {order.yalidine_tracking_id ? (
                            <span className="inline-flex items-center gap-1 rounded-lg bg-indigo-50 px-2.5 py-1.5 text-xs font-mono font-semibold text-indigo-800">
                              <Truck className="h-3.5 w-3.5" />
                              {order.yalidine_tracking_id}
                            </span>
                          ) : (
                            <button
                              type="button"
                              disabled={
                                isBusy ||
                                isYalidineQueued ||
                                order.status === 'fake' ||
                                order.status === 'cancelled'
                              }
                              onClick={() => void handleExportYalidine(order.id)}
                              className="inline-flex items-center gap-1 rounded-lg bg-indigo-600 px-2.5 py-1.5 text-xs font-semibold text-white hover:bg-indigo-700 disabled:opacity-40"
                            >
                              <Truck className="h-3.5 w-3.5" />
                              {isYalidineQueued ? 'En cours...' : 'Exporter vers Yalidine'}
                            </button>
                          )}
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </>
      )}
    </div>
  );
}
