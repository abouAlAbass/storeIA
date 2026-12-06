package templates

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"storestore/internal/sdui"
)

// WilayaShippingOption represents a selectable Algerian wilaya and its COD shipping fees.
type WilayaShippingOption struct {
	Code           int16
	Name           string
	HomeFeeDZD     int64
	StopDeskFeeDZD int64
}

// RenderData carries all validated, escaped data required to render a storefront page.
type RenderData struct {
	StoreName        string
	LogoURL          string
	CanonicalURL     string
	StylesheetURL    string
	TurnstileSiteKey string
	MetaPixelID      string
	TikTokPixelID    string
	IsPreview        bool
	Schema           sdui.PageSchema
	ShippingRates    []WilayaShippingOption
}

// SafeMetaPixelID returns the sanitized Meta Pixel ID when not in preview mode,
// or an empty string if unset or containing unsafe characters.
func (d RenderData) SafeMetaPixelID() string {
	if d.IsPreview {
		return ""
	}
	return sanitizePixelID(d.MetaPixelID)
}

// SafeTikTokPixelID returns the sanitized TikTok Pixel ID when not in preview mode,
// or an empty string if unset or containing unsafe characters.
func (d RenderData) SafeTikTokPixelID() string {
	if d.IsPreview {
		return ""
	}
	return sanitizePixelID(d.TikTokPixelID)
}

func sanitizePixelID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 64 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlnum := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if !isAlnum && c != '_' && c != '-' {
			return ""
		}
	}
	return s
}

// Lang returns the HTML lang attribute ("ar" or "fr").
func (d RenderData) Lang() string {
	if d.Schema.Locale == "fr" {
		return "fr"
	}
	return "ar"
}

// Dir returns the HTML dir attribute ("rtl" for Arabic, "ltr" for French).
func (d RenderData) Dir() string {
	return d.Schema.Dir()
}

// OGLocale returns the OpenGraph locale string ("ar_DZ" or "fr_DZ").
func (d RenderData) OGLocale() string {
	if d.Lang() == "fr" {
		return "fr_DZ"
	}
	return "ar_DZ"
}

// PageTitle resolves the best available title for <title> and og:title.
func (d RenderData) PageTitle() string {
	if t := strings.TrimSpace(d.Schema.SEO.Title); t != "" {
		return t
	}
	for _, b := range d.Schema.Blocks {
		if b.Type == sdui.BlockTypeHero && b.Hero != nil && b.Hero.Headline != "" {
			if d.StoreName != "" {
				return b.Hero.Headline + " | " + d.StoreName
			}
			return b.Hero.Headline
		}
	}
	if d.StoreName != "" {
		return d.StoreName
	}
	return "Storefront"
}

// PageDescription resolves the best available description for meta description and og:description.
func (d RenderData) PageDescription() string {
	if desc := strings.TrimSpace(d.Schema.SEO.Description); desc != "" {
		return desc
	}
	for _, b := range d.Schema.Blocks {
		if b.Type == sdui.BlockTypeHero && b.Hero != nil && b.Hero.Subheadline != "" {
			return b.Hero.Subheadline
		}
	}
	if d.Lang() == "fr" {
		return "Livraison rapide 58 wilayas et paiement à la livraison (COD)."
	}
	return "توصيل سريع إلى 58 ولاية والدفع عند الاستلام."
}

// OGImageURL resolves the best available image URL for og:image and twitter:image.
func (d RenderData) OGImageURL() string {
	if img := strings.TrimSpace(d.Schema.SEO.OGImageURL); img != "" {
		return img
	}
	for _, b := range d.Schema.Blocks {
		if b.Type == sdui.BlockTypeHero && b.Hero != nil && b.Hero.ImageURL != "" {
			return b.Hero.ImageURL
		}
	}
	return ""
}

// SiteName returns the store name for og:site_name.
func (d RenderData) SiteName() string {
	if strings.TrimSpace(d.StoreName) != "" {
		return d.StoreName
	}
	return d.PageTitle()
}

// ThemeStyleMap returns safe, normalized CSS custom properties for inline binding.
func (d RenderData) ThemeStyleMap() map[string]string {
	primary := d.Schema.Theme.BrandPrimary
	if p, err := sdui.NormalizeHexColor(primary); err == nil {
		primary = p
	} else {
		primary = sdui.DefaultBrandPrimary
	}

	onPrimary := d.Schema.Theme.BrandOnPrimary
	if op, err := sdui.NormalizeHexColor(onPrimary); err == nil {
		onPrimary = op
	} else if computed, err := sdui.ComputeContrastYIQ(primary); err == nil {
		onPrimary = computed
	} else {
		onPrimary = sdui.ContrastLightHex
	}

	surface := d.Schema.Theme.BrandSurface
	if s, err := sdui.NormalizeHexColor(surface); err == nil {
		surface = s
	} else {
		surface = sdui.DefaultBrandSurface
	}

	return map[string]string{
		"--brand-primary":    primary,
		"--brand-on-primary": onPrimary,
		"--brand-surface":    surface,
	}
}

// HasStickyFooter reports whether the page includes a StickyFooterCTA block
// so bottom padding can be reserved cleanly.
func (d RenderData) HasStickyFooter() bool {
	for _, b := range d.Schema.Blocks {
		if b.Type == sdui.BlockTypeStickyFooterCTA && b.StickyFooterCTA != nil {
			return true
		}
	}
	return false
}

// FormatPriceDZD formats an integer DZD amount with narrow spaces (e.g. "4 900 DZD").
// Always rendered inside dir="ltr" class="tabular-nums".
func FormatPriceDZD(amount int64, currency string) string {
	if strings.TrimSpace(currency) == "" {
		currency = sdui.DefaultCurrency
	}
	neg := amount < 0
	if neg {
		amount = -amount
	}
	raw := strconv.FormatInt(amount, 10)
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := len(raw) % 3
	if rem > 0 {
		b.WriteString(raw[:rem])
		if len(raw) > rem {
			b.WriteByte(' ')
		}
	}
	for i := rem; i < len(raw); i += 3 {
		b.WriteString(raw[i : i+3])
		if i+3 < len(raw) {
			b.WriteByte(' ')
		}
	}
	b.WriteByte(' ')
	b.WriteString(currency)
	return b.String()
}

// FormatRating formats a numeric rating like "4.9".
func FormatRating(r float64) string {
	return fmt.Sprintf("%.1f", r)
}

// CODCheckoutAlpineInit builds a safely JSON-encoded Alpine x-data expression for CODFormSection.
func CODCheckoutAlpineInit(block sdui.CODFormBlock, data RenderData) string {
	defaultVariant := ""
	if len(block.Variants) > 0 {
		defaultVariant = block.Variants[0]
	}
	actionURL := block.ActionURL
	if actionURL == "" {
		actionURL = sdui.DefaultCODActionURL
	}
	cfg := struct {
		Locale         string `json:"locale"`
		Currency       string `json:"currency"`
		UnitPrice      int64  `json:"unitPrice"`
		IsPreview      bool   `json:"isPreview"`
		ActionURL      string `json:"actionUrl"`
		GeoURL         string `json:"geoUrl"`
		DefaultVariant string `json:"defaultVariant,omitempty"`
	}{
		Locale:         data.Lang(),
		Currency:       data.Schema.Currency,
		UnitPrice:      block.UnitPriceDZD,
		IsPreview:      data.IsPreview,
		ActionURL:      actionURL,
		GeoURL:         "/data/dz-geo-v1.json",
		DefaultVariant: defaultVariant,
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return "codCheckout({})"
	}
	return "codCheckout(" + string(raw) + ")"
}

// UILabels provides minimal localized labels for the COD form and badges.
type UILabels struct {
	FullNameLabel        string
	FullNamePlaceholder  string
	PhoneLabel           string
	PhonePlaceholder     string
	WilayaLabel          string
	WilayaPlaceholder    string
	CommuneLabel         string
	CommunePlaceholder   string
	CommuneLoading       string
	AddressLabel         string
	AddressPlaceholder   string
	VariantLabel         string
	DeliveryModeLabel    string
	DeliveryHome         string
	DeliveryStopDesk     string
	StopDeskUnavailable  string
	QuantityLabel        string
	SubtotalLabel        string
	ShippingLabel        string
	TotalLabel           string
	SubmittingLabel      string
	FreeShippingBadge    string
	VerifiedBuyer        string
	PreviewBanner        string
	ReviewsCountSuffix   string
	ThankYouTitle        string
	ThankYouSubtitle     string
	OrderNumberLabel     string
	CustomerLabel        string
	LocationLabel        string
	WhatsAppConfirmLabel string
	BackToStoreLabel     string
}

// Labels returns localized UI copy based on the page locale ("ar" or "fr").
func (d RenderData) Labels() UILabels {
	return LabelsForLang(d.Lang())
}

// LabelsForLang returns localized UI copy for "fr" or "ar".
func LabelsForLang(lang string) UILabels {
	if lang == "fr" {
		return UILabels{
			FullNameLabel:        "Nom complet",
			FullNamePlaceholder:  "Ex. Karim Benali",
			PhoneLabel:           "Numéro de téléphone",
			PhonePlaceholder:     "0550 12 34 56",
			WilayaLabel:          "Wilaya",
			WilayaPlaceholder:    "Sélectionnez votre wilaya",
			CommuneLabel:         "Commune",
			CommunePlaceholder:   "Sélectionnez votre commune",
			CommuneLoading:       "Chargement des communes…",
			AddressLabel:         "Adresse (optionnel)",
			AddressPlaceholder:   "Rue, cité, bâtiment…",
			VariantLabel:         "Variante",
			DeliveryModeLabel:    "Mode de livraison",
			DeliveryHome:         "À domicile",
			DeliveryStopDesk:     "Stop-Desk (Bureau)",
			StopDeskUnavailable:  "Stop-Desk indisponible dans cette commune",
			QuantityLabel:        "Quantité",
			SubtotalLabel:        "Sous-total",
			ShippingLabel:        "Livraison",
			TotalLabel:           "Total à payer",
			SubmittingLabel:      "Envoi en cours…",
			FreeShippingBadge:    "Livraison gratuite",
			VerifiedBuyer:        "Achat vérifié",
			PreviewBanner:        "Mode prévisualisation — brouillon non publié",
			ReviewsCountSuffix:   "avis",
			ThankYouTitle:        "Merci pour votre commande !",
			ThankYouSubtitle:     "Notre équipe vous appellera très prochainement pour confirmer la livraison.",
			OrderNumberLabel:     "Numéro de commande",
			CustomerLabel:        "Client",
			LocationLabel:        "Destination",
			WhatsAppConfirmLabel: "Confirmer sur WhatsApp",
			BackToStoreLabel:     "Retour à la boutique",
		}
	}
	return UILabels{
		FullNameLabel:        "الاسم الكامل",
		FullNamePlaceholder:  "مثال: محمد بن علي",
		PhoneLabel:           "رقم الهاتف",
		PhonePlaceholder:     "0550 12 34 56",
		WilayaLabel:          "الولاية",
		WilayaPlaceholder:    "اختر ولايتك",
		CommuneLabel:         "البلدية",
		CommunePlaceholder:   "اختر بلديتك",
		CommuneLoading:       "جاري تحميل البلديات…",
		AddressLabel:         "العنوان (اختياري)",
		AddressPlaceholder:   "الشارع، الحي، العمارة…",
		VariantLabel:         "الخيار / اللون",
		DeliveryModeLabel:    "طريقة التوصيل",
		DeliveryHome:         "توصيل للمنزل",
		DeliveryStopDesk:     "استلام من المكتب (Stop-Desk)",
		StopDeskUnavailable:  "خدمة الاستلام من المكتب غير متوفرة في هذه البلدية",
		QuantityLabel:        "الكمية",
		SubtotalLabel:        "المجموع الفرعي",
		ShippingLabel:        "التوصيل",
		TotalLabel:           "المجموع الكلي",
		SubmittingLabel:      "جاري تأكيد الطلب…",
		FreeShippingBadge:    "توصيل مجاني",
		VerifiedBuyer:        "طلب موثق",
		PreviewBanner:        "وضع المعاينة — مسودة غير منشورة",
		ReviewsCountSuffix:   "تقييم",
		ThankYouTitle:        "شكراً لطلبك!",
		ThankYouSubtitle:     "سيتصل بك فريقنا قريباً لتأكيد الطلب وشحنه إليك.",
		OrderNumberLabel:     "رقم الطلب",
		CustomerLabel:        "الزبون",
		LocationLabel:        "العنوان",
		WhatsAppConfirmLabel: "تأكيد الطلب عبر واتساب",
		BackToStoreLabel:     "العودة إلى المتجر",
	}
}

// ThankYouItem represents a line item shown on the order confirmation page.
type ThankYouItem struct {
	Label        string
	Variant      string
	Quantity     int
	LineTotalDZD int64
}

// ThankYouRenderData carries all data needed to render the order confirmation page.
type ThankYouRenderData struct {
	StoreName     string
	LogoURL       string
	StylesheetURL string
	Locale        string
	Currency      string
	BrandPrimary  string
	BrandSurface  string
	OrderNumber   string
	CustomerName  string
	CustomerPhone string
	WilayaName    string
	Commune       string
	DeliveryType  string
	Items         []ThankYouItem
	SubtotalDZD   int64
	ShippingDZD   int64
	TotalDZD      int64
	WhatsAppURL   string
}

// Lang returns "fr" or "ar".
func (d ThankYouRenderData) Lang() string {
	if d.Locale == "fr" {
		return "fr"
	}
	return "ar"
}

// Dir returns "ltr" for French and "rtl" for Arabic.
func (d ThankYouRenderData) Dir() string {
	if d.Lang() == "fr" {
		return "ltr"
	}
	return "rtl"
}

// Labels returns localized labels for the Thank You page.
func (d ThankYouRenderData) Labels() UILabels {
	return LabelsForLang(d.Lang())
}

// ThemeStyleMap computes safe CSS custom properties for the Thank You page.
func (d ThankYouRenderData) ThemeStyleMap() map[string]string {
	primary := d.BrandPrimary
	if p, err := sdui.NormalizeHexColor(primary); err == nil {
		primary = p
	} else {
		primary = sdui.DefaultBrandPrimary
	}
	onPrimary, err := sdui.ComputeContrastYIQ(primary)
	if err != nil {
		onPrimary = sdui.ContrastLightHex
	}
	surface := d.BrandSurface
	if s, err := sdui.NormalizeHexColor(surface); err == nil {
		surface = s
	} else {
		surface = sdui.DefaultBrandSurface
	}
	return map[string]string{
		"--brand-primary":    primary,
		"--brand-on-primary": onPrimary,
		"--brand-surface":    surface,
	}
}
