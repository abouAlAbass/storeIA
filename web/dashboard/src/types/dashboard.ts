import type { PageSchema } from './sdui';

export type AILanguage = 'fr' | 'ar' | 'darija';

export type OrderStatus =
  | 'new'
  | 'confirmed'
  | 'shipped'
  | 'delivered'
  | 'returned'
  | 'cancelled'
  | 'fake';

export interface UserSession {
  user_id: string;
  tenant_id: string;
  email: string;
  role: string;
  store_id?: string;
  store_name?: string;
  subdomain?: string;
  ai_credits_remaining?: number;
}

export interface GeneratePageInput {
  product_name: string;
  product_description: string;
  price_dzd: number;
  compare_at_price_dzd?: number;
  language: AILanguage;
  image_url?: string;
  brand_primary?: string;
  variants?: string[];
  target_audience?: string;
  selling_points?: string[];
}

export interface GeneratePageResponse {
  schema: PageSchema;
  credits_remaining: number;
  cached_prompt_used: boolean;
}

export interface PresignUploadRequest {
  content_type: 'image/webp';
  content_length: number;
  variant: 'full' | 'thumb';
}

export interface PresignedUploadResponse {
  upload_url: string;
  public_url: string;
  object_key: string;
  method: string;
  required_headers: Record<string, string>;
  expires_at: string;
}

export interface UploadedImagePair {
  fullUrl: string;
  thumbUrl: string;
  fullBytes: number;
  thumbBytes: number;
  originalBytes: number;
  previewObjectUrl: string;
}

export interface OrderLineItem {
  pack_id?: string;
  label: string;
  variant?: string;
  quantity: number;
  unit_price_dzd: number;
  line_total_dzd: number;
}

export interface OrderRecord {
  id: string;
  order_number: string;
  status: OrderStatus;
  customer_name: string;
  customer_phone: string;
  wilaya_code: number;
  wilaya_name: string;
  commune: string;
  address: string;
  delivery_type: 'home' | 'stop_desk';
  items: OrderLineItem[];
  subtotal_dzd: number;
  shipping_dzd: number;
  discount_dzd: number;
  total_dzd: number;
  notes: string;
  yalidine_tracking_id: string;
  risk_score: number;
  risk_factors: string[];
  created_at: string;
}

export interface StoreIntegrations {
  store_id: string;
  store_name: string;
  subdomain: string;
  logo_url: string;
  whatsapp_phone: string;
  meta_pixel_id: string;
  has_meta_capi_token: boolean;
  tiktok_pixel_id: string;
  has_tiktok_access_token: boolean;
  has_yalidine_credentials: boolean;
  yalidine_from_wilaya_id: number;
  telegram_chat_id: string;
}

export interface UpdateStoreIntegrationsInput {
  store_name?: string;
  logo_url?: string;
  whatsapp_phone?: string;
  meta_pixel_id?: string;
  meta_capi_token?: string;
  tiktok_pixel_id?: string;
  tiktok_access_token?: string;
  yalidine_api_id?: string;
  yalidine_api_token?: string;
  yalidine_from_wilaya_id?: number;
  telegram_chat_id?: string;
}

export interface PageRecord {
  id: string;
  slug: string;
  title: string;
  status: 'draft' | 'published' | 'archived';
  version: number;
  store_name: string;
  logo_url: string;
  sdui_schema: PageSchema;
}
