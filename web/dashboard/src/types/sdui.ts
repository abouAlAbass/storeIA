export type BlockType =
  | 'hero'
  | 'offer_packs'
  | 'cod_form'
  | 'benefits_grid'
  | 'reviews'
  | 'sticky_footer_cta';

export type BenefitIcon =
  | ''
  | 'truck'
  | 'shield'
  | 'check'
  | 'sparkles'
  | 'clock'
  | 'phone'
  | 'gift'
  | 'star';

export interface Theme {
  brand_primary?: string;
  brand_on_primary?: string;
  brand_surface?: string;
}

export interface SEO {
  title?: string;
  description?: string;
  og_image_url?: string;
}

export interface HeroBlockProps {
  badge?: string;
  headline: string;
  subheadline?: string;
  image_url: string;
  image_alt?: string;
  price_dzd: number;
  compare_at_price_dzd?: number;
  cta_label: string;
  cta_target?: string;
}

export interface OfferPack {
  id: string;
  label: string;
  quantity: number;
  price_dzd: number;
  compare_at_price_dzd?: number;
  badge?: string;
  free_shipping?: boolean;
  is_default?: boolean;
}

export interface OfferPacksBlockProps {
  title: string;
  subtitle?: string;
  packs: OfferPack[];
}

export interface CODFormBlockProps {
  anchor_id?: string;
  title: string;
  subtitle?: string;
  submit_label: string;
  unit_price_dzd: number;
  variants?: string[];
  enable_stop_desk: boolean;
  show_quantity: boolean;
  reassurance_text?: string;
  action_url?: string;
}

export interface BenefitItem {
  icon?: BenefitIcon;
  title: string;
  description?: string;
}

export interface BenefitsGridBlockProps {
  title: string;
  subtitle?: string;
  items: BenefitItem[];
}

export interface ReviewItem {
  author: string;
  wilaya?: string;
  rating: number;
  comment: string;
  verified?: boolean;
}

export interface ReviewsBlockProps {
  title: string;
  average_rating?: number;
  total_reviews?: number;
  items: ReviewItem[];
}

export interface StickyFooterCTAProps {
  label: string;
  price_dzd?: number;
  subtext?: string;
  target?: string;
}

export type Block =
  | { id?: string; type: 'hero'; props: HeroBlockProps }
  | { id?: string; type: 'offer_packs'; props: OfferPacksBlockProps }
  | { id?: string; type: 'cod_form'; props: CODFormBlockProps }
  | { id?: string; type: 'benefits_grid'; props: BenefitsGridBlockProps }
  | { id?: string; type: 'reviews'; props: ReviewsBlockProps }
  | { id?: string; type: 'sticky_footer_cta'; props: StickyFooterCTAProps };

export interface PageSchema {
  schema_version: 1;
  locale: 'ar' | 'fr';
  currency: string;
  theme: Theme;
  seo: SEO;
  blocks: Block[];
}

export function computeContrastYIQ(hexColor: string): '#111827' | '#FFFFFF' {
  const cleaned = hexColor.trim().replace(/^#/, '');
  const full =
    cleaned.length === 3
      ? cleaned
          .split('')
          .map((c) => c + c)
          .join('')
      : cleaned;
  if (!/^[0-9a-fA-F]{6}$/.test(full)) {
    return '#FFFFFF';
  }
  const r = parseInt(full.slice(0, 2), 16);
  const g = parseInt(full.slice(2, 4), 16);
  const b = parseInt(full.slice(4, 6), 16);
  const yiq = (r * 299 + g * 587 + b * 114) / 1000;
  return yiq >= 128 ? '#111827' : '#FFFFFF';
}
