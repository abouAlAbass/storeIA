package sdui

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestComputeContrastYIQ(t *testing.T) {
	tests := []struct {
		hex  string
		want string
	}{
		{"#000000", ContrastLightHex},
		{"#111827", ContrastLightHex},
		{"#1d4ed8", ContrastLightHex},
		{"#dc2626", ContrastLightHex},
		{"#047857", ContrastLightHex},
		{"#000", ContrastLightHex},
		{"#ffffff", ContrastDarkHex},
		{"#fff", ContrastDarkHex},
		{"#facc15", ContrastDarkHex},
		{"#fde047", ContrastDarkHex},
		{"#e5e7eb", ContrastDarkHex},
		{"#38bdf8", ContrastDarkHex},
	}

	for _, tc := range tests {
		got, err := ComputeContrastYIQ(tc.hex)
		if err != nil {
			t.Fatalf("ComputeContrastYIQ(%q) unexpected error: %v", tc.hex, err)
		}
		if got != tc.want {
			t.Errorf("ComputeContrastYIQ(%q) = %q, want %q", tc.hex, got, tc.want)
		}
	}

	if _, err := ComputeContrastYIQ("111827"); err == nil {
		t.Error("expected error for missing # prefix")
	}
	if _, err := ComputeContrastYIQ("#ZZZZZZ"); err == nil {
		t.Error("expected error for invalid hex digits")
	}
}

func TestParseAndValidateAllMVPBlocks(t *testing.T) {
	raw := []byte(`{
		"schema_version": 1,
		"locale": "ar",
		"theme": {
			"brand_primary": "#facc15",
			"brand_surface": "#ffffff"
		},
		"seo": {
			"title": "ساعة ذكية أصلية",
			"description": "الدفع عند الاستلام في 58 ولاية",
			"og_image_url": "https://cdn.example.dz/watch.webp"
		},
		"blocks": [
			{
				"id": "hero-1",
				"type": "hero",
				"props": {
					"badge": "تخفيض 40%",
					"headline": "ساعة ذكية مقاومة للماء",
					"subheadline": "توصيل سريع إلى 58 ولاية والدفع عند الاستلام",
					"image_url": "https://cdn.example.dz/watch.webp",
					"price_dzd": 4900,
					"compare_at_price_dzd": 7900,
					"cta_label": "اطلب الآن"
				}
			},
			{
				"id": "packs-1",
				"type": "offer_packs",
				"props": {
					"title": "اختر العرض المناسب لك",
					"packs": [
						{"id": "p1", "label": "قطعة واحدة", "quantity": 1, "price_dzd": 4900},
						{"id": "p2", "label": "قطعتان - توصيل مجاني", "quantity": 2, "price_dzd": 8500, "compare_at_price_dzd": 9800, "badge": "الأكثر طلباً", "free_shipping": true, "is_default": true}
					]
				}
			},
			{
				"id": "cod-1",
				"type": "cod_form",
				"props": {
					"title": "أكمل طلبك الآن",
					"submit_label": "تأكيد الطلب",
					"unit_price_dzd": 4900,
					"enable_stop_desk": true,
					"show_quantity": true,
					"reassurance_text": "الدفع عند الاستلام بعد المعاينة"
				}
			},
			{
				"id": "benefits-1",
				"type": "benefits_grid",
				"props": {
					"title": "لماذا يختارنا عملاؤنا؟",
					"items": [
						{"icon": "truck", "title": "توصيل 58 ولاية", "description": "توصيل سريع للمنزل أو المكتب"},
						{"icon": "shield", "title": "ضمان الجودة", "description": "فحص المنتج قبل الدفع"}
					]
				}
			},
			{
				"id": "reviews-1",
				"type": "reviews",
				"props": {
					"title": "آراء الزبائن",
					"average_rating": 4.9,
					"total_reviews": 128,
					"items": [
						{"author": "أمين ب.", "wilaya": "الجزائر", "rating": 5, "comment": "منتج ممتاز وتوصيل في 24 ساعة", "verified": true}
					]
				}
			},
			{
				"id": "sticky-1",
				"type": "sticky_footer_cta",
				"props": {
					"label": "اطلب الآن",
					"price_dzd": 4900,
					"subtext": "الدفع عند الاستلام"
				}
			}
		]
	}`)

	schema, err := ParseAndValidate(raw)
	if err != nil {
		t.Fatalf("ParseAndValidate returned error: %v", err)
	}

	if schema.Theme.BrandPrimary != "#FACC15" {
		t.Errorf("expected normalized primary #FACC15, got %q", schema.Theme.BrandPrimary)
	}
	if schema.Theme.BrandOnPrimary != ContrastDarkHex {
		t.Errorf("expected automatic YIQ contrast %q for yellow primary, got %q", ContrastDarkHex, schema.Theme.BrandOnPrimary)
	}
	if schema.Dir() != "rtl" {
		t.Errorf("expected dir rtl for locale ar, got %q", schema.Dir())
	}
	if len(schema.Blocks) != 6 {
		t.Fatalf("expected 6 blocks, got %d", len(schema.Blocks))
	}
	if schema.Blocks[0].Hero.CTATarget != DefaultCODAnchor {
		t.Errorf("expected default cta_target %q, got %q", DefaultCODAnchor, schema.Blocks[0].Hero.CTATarget)
	}
	if schema.Blocks[2].CODForm.AnchorID != "cod-form" {
		t.Errorf("expected default anchor_id 'cod-form', got %q", schema.Blocks[2].CODForm.AnchorID)
	}

	// Verify round-trip JSON marshaling and unmarshaling.
	encoded, err := json.Marshal(schema)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	if _, err := ParseAndValidate(encoded); err != nil {
		t.Fatalf("round-trip ParseAndValidate failed: %v", err)
	}
}

func TestParseAndValidateRejectsInvalidSchemas(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "wrong schema_version",
			raw:  `{"schema_version":2,"blocks":[{"type":"sticky_footer_cta","props":{"label":"Order"}}]}`,
		},
		{
			name: "unknown block type",
			raw:  `{"schema_version":1,"blocks":[{"type":"raw_html","props":{"html":"<script>alert(1)</script>"}}]}`,
		},
		{
			name: "xss javascript image url",
			raw:  `{"schema_version":1,"blocks":[{"type":"hero","props":{"headline":"Test","image_url":"javascript:alert(1)","price_dzd":1000,"cta_label":"Buy"}}]}`,
		},
		{
			name: "unknown field in props",
			raw:  `{"schema_version":1,"blocks":[{"type":"sticky_footer_cta","props":{"label":"Buy","evil":"x"}}]}`,
		},
		{
			name: "empty blocks",
			raw:  `{"schema_version":1,"blocks":[]}`,
		},
		{
			name: "invalid locale",
			raw:  `{"schema_version":1,"locale":"en","blocks":[{"type":"sticky_footer_cta","props":{"label":"Buy"}}]}`,
		},
		{
			name: "invalid hex color",
			raw:  `{"schema_version":1,"theme":{"brand_primary":"red;background:url(x)"},"blocks":[{"type":"sticky_footer_cta","props":{"label":"Buy"}}]}`,
		},
		{
			name: "invalid review rating",
			raw:  `{"schema_version":1,"blocks":[{"type":"reviews","props":{"title":"Avis","items":[{"author":"Ali","rating":6,"comment":"Top"}]}}]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseAndValidate([]byte(tc.raw))
			if err == nil {
				t.Fatalf("expected error for case %q, got nil", tc.name)
			}
			if !errors.Is(err, ErrInvalidSchema) {
				t.Errorf("expected ErrInvalidSchema, got %v", err)
			}
		})
	}

	// Oversized payload
	huge := `{"schema_version":1,"blocks":[]}` + strings.Repeat(" ", MaxSchemaBytes)
	if _, err := ParseAndValidate([]byte(huge)); !errors.Is(err, ErrInvalidSchema) {
		t.Errorf("expected ErrInvalidSchema for oversized payload, got %v", err)
	}
}
