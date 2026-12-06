package templates

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"storestore/internal/sdui"
)

var forbiddenPhysicalTailwindRegex = regexp.MustCompile(`\b(?:ml|mr|pl|pr|left|right|text-left|text-right|rounded-l|rounded-r)(?:-[a-zA-Z0-9\[\]./]+)?\b`)

func TestTemplatesUseOnlyLogicalTailwindProperties(t *testing.T) {
	files, err := filepath.Glob("*.templ")
	if err != nil {
		t.Fatalf("glob .templ files: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("expected at least one .templ file")
	}

	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if match := forbiddenPhysicalTailwindRegex.FindString(string(raw)); match != "" {
			t.Errorf("%s contains forbidden physical Tailwind class %q; use logical RTL properties (ms-, me-, ps-, pe-, start-, end-, text-start, text-end, rounded-s-, rounded-e-)", file, match)
		}
	}
}

func TestPageRenderFullMVPAndSecurity(t *testing.T) {
	schema := sdui.PageSchema{
		SchemaVersion: 1,
		Locale:        "ar",
		Currency:      "DZD",
		Theme: sdui.Theme{
			BrandPrimary: "#FACC15",
			BrandSurface: "#FFFFFF",
		},
		SEO: sdui.SEO{
			Title:       "ساعة ذكية <script>alert(1)</script>",
			Description: "توصيل 58 ولاية والدفع عند الاستلام",
			OGImageURL:  "https://cdn.example.dz/watch.webp",
		},
		Blocks: []sdui.Block{
			{
				ID:   "h1",
				Type: sdui.BlockTypeHero,
				Hero: &sdui.HeroBlock{
					Badge:             "تخفيض",
					Headline:          "ساعة ذكية <b>XSS</b>",
					Subheadline:       "ضمان لمدة سنة",
					ImageURL:          "https://cdn.example.dz/watch.webp",
					PriceDZD:          4900,
					CompareAtPriceDZD: 7900,
					CTALabel:          "اطلب الآن",
				},
			},
			{
				ID:   "p1",
				Type: sdui.BlockTypeOfferPacks,
				OfferPacks: &sdui.OfferPacksBlock{
					Title: "اختر عرضك",
					Packs: []sdui.OfferPack{
						{ID: "pack-1", Label: "قطعة واحدة", Quantity: 1, PriceDZD: 4900, IsDefault: true},
						{ID: "pack-2", Label: "قطعتان", Quantity: 2, PriceDZD: 8500, FreeShipping: true},
					},
				},
			},
			{
				ID:   "c1",
				Type: sdui.BlockTypeCODForm,
				CODForm: &sdui.CODFormBlock{
					Title:          "أكمل طلبك",
					SubmitLabel:    "تأكيد الطلب",
					UnitPriceDZD:   4900,
					EnableStopDesk: true,
					ShowQuantity:   true,
				},
			},
			{
				ID:   "b1",
				Type: sdui.BlockTypeBenefitsGrid,
				BenefitsGrid: &sdui.BenefitsGridBlock{
					Title: "المميزات",
					Items: []sdui.BenefitItem{
						{Icon: "truck", Title: "توصيل سريع", Description: "58 ولاية"},
					},
				},
			},
			{
				ID:   "r1",
				Type: sdui.BlockTypeReviews,
				Reviews: &sdui.ReviewsBlock{
					Title:         "آراء الزبائن",
					AverageRating: 4.9,
					TotalReviews:  42,
					Items: []sdui.ReviewItem{
						{Author: "كريم", Wilaya: "الجزائر", Rating: 5, Comment: "ممتاز", Verified: true},
					},
				},
			},
			{
				ID:   "s1",
				Type: sdui.BlockTypeStickyFooterCTA,
				StickyFooterCTA: &sdui.StickyFooterCTA{
					Label:    "اطلب الآن",
					PriceDZD: 4900,
					Subtext:  "الدفع عند الاستلام",
				},
			},
		},
	}

	if err := sdui.Validate(&schema); err != nil {
		t.Fatalf("sdui.Validate failed: %v", err)
	}

	data := RenderData{
		StoreName:    "متجر النور",
		CanonicalURL: "https://noor.domaine.dz/",
		Schema:       schema,
		ShippingRates: []WilayaShippingOption{
			{Code: 16, Name: "Alger", HomeFeeDZD: 400, StopDeskFeeDZD: 250},
		},
	}

	var buf bytes.Buffer
	if err := Page(data).Render(context.Background(), &buf); err != nil {
		t.Fatalf("Page.Render failed: %v", err)
	}
	html := buf.String()

	requiredSnippets := []string{
		`<html lang="ar" dir="rtl"`,
		`--brand-primary:#FACC15`,
		`--brand-on-primary:#111827`,
		`--brand-surface:#FFFFFF`,
		`property="og:type" content="product"`,
		`property="og:site_name" content="متجر النور"`,
		`property="og:locale" content="ar_DZ"`,
		`property="og:title"`,
		`property="og:description"`,
		`property="og:url" content="https://noor.domaine.dz/"`,
		`property="og:image" content="https://cdn.example.dz/watch.webp"`,
		`dir="ltr" class="tabular-nums`,
		`name="customer_phone" type="tel" inputmode="numeric" dir="ltr"`,
		`tabular-nums`,
		`4 900 DZD`,
		`name="event_id" value=""`,
	}
	for _, s := range requiredSnippets {
		if !strings.Contains(html, s) {
			t.Errorf("rendered HTML missing expected snippet %q", s)
		}
	}

	if strings.Contains(html, "<script>alert(1)</script>") {
		t.Error("XSS payload in SEO title was not escaped")
	}
	if strings.Contains(html, "<b>XSS</b>") {
		t.Error("XSS payload in hero headline was not escaped")
	}
}

func TestPixelInjectionPreviewAndSanitization(t *testing.T) {
	base := RenderData{
		StoreName:     "Store",
		MetaPixelID:   "987654321098765",
		TikTokPixelID: "TTPIXEL_01",
		Schema: sdui.PageSchema{
			SchemaVersion: 1,
			Locale:        "fr",
			Currency:      "DZD",
		},
	}

	t.Run("non-preview renders sanitized pixels", func(t *testing.T) {
		var buf bytes.Buffer
		if err := Page(base).Render(context.Background(), &buf); err != nil {
			t.Fatalf("Page.Render failed: %v", err)
		}
		html := buf.String()
		if !strings.Contains(html, `data-meta-pixel="987654321098765"`) {
			t.Error("expected Meta pixel script in non-preview HTML")
		}
		if !strings.Contains(html, `data-tiktok-pixel="TTPIXEL_01"`) {
			t.Error("expected TikTok pixel script in non-preview HTML")
		}
	})

	t.Run("preview suppresses pixels even when IDs are present", func(t *testing.T) {
		preview := base
		preview.IsPreview = true
		var buf bytes.Buffer
		if err := Page(preview).Render(context.Background(), &buf); err != nil {
			t.Fatalf("Page.Render failed: %v", err)
		}
		html := buf.String()
		if strings.Contains(html, "fbevents.js") || strings.Contains(html, "analytics.tiktok.com") {
			t.Error("expected pixels to be suppressed in preview mode")
		}
	})

	t.Run("unsafe pixel IDs are rejected", func(t *testing.T) {
		xss := base
		xss.MetaPixelID = `123"><script>alert(1)</script>`
		xss.TikTokPixelID = `TT';alert(1);//`
		var buf bytes.Buffer
		if err := Page(xss).Render(context.Background(), &buf); err != nil {
			t.Fatalf("Page.Render failed: %v", err)
		}
		html := buf.String()
		if strings.Contains(html, "fbevents.js") || strings.Contains(html, "analytics.tiktok.com") || strings.Contains(html, "alert(1)") {
			t.Error("unsafe pixel IDs should not be rendered")
		}
	})
}
