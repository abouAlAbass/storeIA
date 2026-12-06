import type { PageSchema } from '../types/sdui';

export function createDefaultPageSchema(): PageSchema {
  return {
    schema_version: 1,
    locale: 'ar',
    currency: 'DZD',
    theme: {
      brand_primary: '#0F172A',
      brand_on_primary: '#FFFFFF',
      brand_surface: '#FFFFFF',
    },
    seo: {
      title: 'عرض خاص — الدفع عند الاستلام 58 ولاية',
      description: 'اطلب الآن واستفد من التوصيل السريع لـ 58 ولاية مع الدفع عند الاستلام.',
    },
    blocks: [
      {
        id: 'hero-1',
        type: 'hero',
        props: {
          badge: 'عرض محدود • توصيل 58 ولاية',
          headline: 'منتج أصلي بجودة عالية وبأفضل سعر في الجزائر',
          subheadline: 'اطلب الآن بدون بطاقة بنكية — الدفع نقداً عند الاستلام بعد المعاينة.',
          image_url: '/assets/placeholder-product.webp',
          image_alt: 'صورة المنتج',
          price_dzd: 4500,
          compare_at_price_dzd: 6200,
          cta_label: 'اطلب الآن — الدفع عند الاستلام',
          cta_target: '#cod-form',
        },
      },
      {
        id: 'offers-1',
        type: 'offer_packs',
        props: {
          title: 'اختر العرض المناسب لك',
          subtitle: 'وفر أكثر عند طلب قطعتين أو أكثر',
          packs: [
            {
              id: 'pack-1',
              label: 'قطعة واحدة',
              quantity: 1,
              price_dzd: 4500,
              compare_at_price_dzd: 6200,
              free_shipping: false,
              is_default: true,
            },
            {
              id: 'pack-2',
              label: 'قطعتين (الأكثر طلباً)',
              quantity: 2,
              price_dzd: 8200,
              compare_at_price_dzd: 12400,
              badge: 'توصيل مجاني',
              free_shipping: true,
              is_default: false,
            },
          ],
        },
      },
      {
        id: 'cod-1',
        type: 'cod_form',
        props: {
          anchor_id: 'cod-form',
          title: 'أكمل طلبك في أقل من دقيقة',
          subtitle: 'الدفع نقداً عند استلام الطرد في منزلك أو مكتب التوصيل',
          submit_label: 'تأكيد الطلب الآن',
          unit_price_dzd: 4500,
          variants: ['أسود', 'أبيض'],
          enable_stop_desk: true,
          show_quantity: true,
          reassurance_text: 'ضمان الاستبدال خلال 7 أيام • لا حاجة لبطاقة بنكية',
          action_url: '/api/public/orders',
        },
      },
      {
        id: 'benefits-1',
        type: 'benefits_grid',
        props: {
          title: 'لماذا يختارنا الزبائن في الجزائر؟',
          items: [
            {
              icon: 'truck',
              title: 'توصيل سريع 58 ولاية',
              description: 'توصيل لباب المنزل أو لمكتب Stop Desk خلال 24 إلى 72 ساعة.',
            },
            {
              icon: 'shield',
              title: 'الدفع عند الاستلام',
              description: 'افحص طلبك قبل الدفع بكل أمان وثقة.',
            },
            {
              icon: 'check',
              title: 'جودة مضمونة',
              description: 'منتج مختار بعناية مع خدمة زبائن متوفرة 7/7.',
            },
          ],
        },
      },
      {
        id: 'reviews-1',
        type: 'reviews',
        props: {
          title: 'آراء زبائننا',
          average_rating: 4.9,
          total_reviews: 128,
          items: [
            {
              author: 'أمين ب.',
              wilaya: 'الجزائر',
              rating: 5,
              comment: 'وصلني الطلب في 24 ساعة والجودة ممتازة جداً. أنصح به!',
              verified: true,
            },
            {
              author: 'سارة م.',
              wilaya: 'وهران',
              rating: 5,
              comment: 'نفس الصورة تماماً والتعامل راقي جداً.',
              verified: true,
            },
          ],
        },
      },
      {
        id: 'sticky-1',
        type: 'sticky_footer_cta',
        props: {
          label: 'اطلب الآن',
          price_dzd: 4500,
          subtext: 'الدفع عند الاستلام',
          target: '#cod-form',
        },
      },
    ],
  };
}
