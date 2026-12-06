import type {
  GeneratePageInput,
  GeneratePageResponse,
  OrderRecord,
  OrderStatus,
  PageRecord,
  PresignUploadRequest,
  PresignedUploadResponse,
  StoreIntegrations,
  UpdateStoreIntegrationsInput,
  UserSession,
} from '../types/dashboard';
import type { PageSchema } from '../types/sdui';

export class ApiError extends Error {
  readonly status: number;

  constructor(status: number, message: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

async function parseErrorMessage(res: Response): Promise<string> {
  try {
    const data = (await res.json()) as { error?: string };
    if (typeof data.error === 'string' && data.error.trim() !== '') {
      return data.error;
    }
  } catch {
    // Fallback to plain text
  }
  const text = await res.text().catch(() => '');
  return text.trim() || `Erreur HTTP ${res.status}`;
}

async function requestJSON<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, {
    credentials: 'same-origin',
    ...init,
    headers: {
      'Content-Type': 'application/json',
      ...(init?.headers ?? {}),
    },
  });
  if (!res.ok) {
    throw new ApiError(res.status, await parseErrorMessage(res));
  }
  if (res.status === 204) {
    return undefined as T;
  }
  return (await res.json()) as T;
}

export const api = {
  getSession(): Promise<UserSession> {
    return requestJSON<UserSession>('/api/v1/auth/me', { method: 'GET' });
  },

  login(payload: { subdomain: string; email: string; password: string }): Promise<{ tenant_id: string }> {
    return requestJSON('/api/v1/auth/login', {
      method: 'POST',
      body: JSON.stringify(payload),
    });
  },

  register(payload: {
    email: string;
    password: string;
    full_name: string;
    phone?: string;
    store_name: string;
    subdomain: string;
    default_locale: 'ar' | 'fr';
  }): Promise<unknown> {
    return requestJSON('/api/v1/auth/register', {
      method: 'POST',
      body: JSON.stringify(payload),
    });
  },

  logout(): Promise<void> {
    return requestJSON<void>('/api/v1/auth/logout', { method: 'POST' });
  },

  presignUpload(payload: PresignUploadRequest): Promise<PresignedUploadResponse> {
    return requestJSON<PresignedUploadResponse>('/api/v1/uploads/presign', {
      method: 'POST',
      body: JSON.stringify(payload),
    });
  },

  generatePageWithAI(payload: GeneratePageInput): Promise<GeneratePageResponse> {
    return requestJSON<GeneratePageResponse>('/api/v1/ai/generate-page', {
      method: 'POST',
      body: JSON.stringify(payload),
    });
  },

  async renderPreviewHTML(
    payload: { store_name?: string; logo_url?: string; sdui_schema: PageSchema },
    signal?: AbortSignal,
  ): Promise<string> {
    const res = await fetch('/api/v1/preview/render', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      signal,
    });
    if (!res.ok) {
      throw new ApiError(res.status, await parseErrorMessage(res));
    }
    return res.text();
  },

  getCurrentPage(): Promise<PageRecord> {
    return requestJSON<PageRecord>('/api/v1/pages/current', { method: 'GET' });
  },

  saveCurrentPage(payload: { title: string; sdui_schema: PageSchema }): Promise<PageRecord> {
    return requestJSON<PageRecord>('/api/v1/pages/current', {
      method: 'PUT',
      body: JSON.stringify(payload),
    });
  },

  publishCurrentPage(): Promise<PageRecord> {
    return requestJSON<PageRecord>('/api/v1/pages/current/publish', {
      method: 'POST',
    });
  },

  getStoreIntegrations(): Promise<StoreIntegrations> {
    return requestJSON<StoreIntegrations>('/api/v1/store/integrations', { method: 'GET' });
  },

  updateStoreIntegrations(payload: UpdateStoreIntegrationsInput): Promise<StoreIntegrations> {
    return requestJSON<StoreIntegrations>('/api/v1/store/integrations', {
      method: 'PUT',
      body: JSON.stringify(payload),
    });
  },

  listOrders(status?: OrderStatus | 'all'): Promise<{ orders: OrderRecord[] }> {
    const qs = status && status !== 'all' ? `?status=${encodeURIComponent(status)}` : '';
    return requestJSON<{ orders: OrderRecord[] }>(`/api/v1/orders${qs}`, { method: 'GET' });
  },

  updateOrderStatus(orderId: string, status: OrderStatus): Promise<OrderRecord> {
    return requestJSON<OrderRecord>(`/api/v1/orders/${encodeURIComponent(orderId)}/status`, {
      method: 'PATCH',
      body: JSON.stringify({ status }),
    });
  },

  exportOrderToYalidine(orderId: string): Promise<{ status: string; order_id: string }> {
    return requestJSON<{ status: string; order_id: string }>(
      `/api/v1/orders/${encodeURIComponent(orderId)}/yalidine`,
      { method: 'POST' },
    );
  },

  getOrdersCSVExportUrl(format: 'zr_express' | 'maystro', status?: OrderStatus | 'all'): string {
    const params = new URLSearchParams({ format });
    if (status && status !== 'all') {
      params.set('status', status);
    }
    return `/api/v1/orders/export.csv?${params.toString()}`;
  },
};
