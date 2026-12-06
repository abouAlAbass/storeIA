package sdui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	// CurrentSchemaVersion is the only supported MVP SDUI schema version.
	CurrentSchemaVersion = 1

	// DefaultLocale is the default Algerian storefront locale (Arabic RTL).
	DefaultLocale = "ar"

	// DefaultCurrency is the default storefront currency.
	DefaultCurrency = "DZD"

	// Default theme colors aligned with the stores table defaults.
	DefaultBrandPrimary = "#111827"
	DefaultBrandSurface = "#FFFFFF"

	// YIQ contrast outputs for --brand-on-primary.
	ContrastDarkHex  = "#111827"
	ContrastLightHex = "#FFFFFF"

	// YIQ threshold (0..255) separating dark backgrounds from light backgrounds.
	yiqContrastThreshold = 128

	// Default anchor for COD checkout scrolling.
	DefaultCODAnchor = "#cod-form"

	// DefaultCODActionURL is the default public COD order endpoint.
	DefaultCODActionURL = "/api/public/orders"
)

// BlockType identifies one of the 6 MVP SDUI blocks.
type BlockType string

const (
	BlockTypeHero            BlockType = "hero"
	BlockTypeOfferPacks      BlockType = "offer_packs"
	BlockTypeCODForm         BlockType = "cod_form"
	BlockTypeBenefitsGrid    BlockType = "benefits_grid"
	BlockTypeReviews         BlockType = "reviews"
	BlockTypeStickyFooterCTA BlockType = "sticky_footer_cta"
)

// PageSchema is the versioned root JSONB document rendered by the SSR Storefront.
type PageSchema struct {
	SchemaVersion int     `json:"schema_version"`
	Locale        string  `json:"locale,omitempty"`
	Currency      string  `json:"currency,omitempty"`
	Theme         Theme   `json:"theme,omitempty"`
	SEO           SEO     `json:"seo,omitempty"`
	Blocks        []Block `json:"blocks"`
}

// Dir returns the HTML text direction ("rtl" for Arabic, "ltr" for French).
func (p PageSchema) Dir() string {
	if p.Locale == "fr" {
		return "ltr"
	}
	return "rtl"
}

// Theme defines dynamic storefront CSS variables (--brand-primary, --brand-on-primary, --brand-surface).
type Theme struct {
	BrandPrimary   string `json:"brand_primary,omitempty"`
	BrandOnPrimary string `json:"brand_on_primary,omitempty"`
	BrandSurface   string `json:"brand_surface,omitempty"`
}

// SEO defines page-level metadata used for HTML <head> and OpenGraph tags.
type SEO struct {
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	OGImageURL  string `json:"og_image_url,omitempty"`
}

// Block is a strongly typed union for the 6 MVP storefront blocks.
type Block struct {
	ID              string             `json:"id,omitempty"`
	Type            BlockType          `json:"type"`
	Hero            *HeroBlock         `json:"-"`
	OfferPacks      *OfferPacksBlock   `json:"-"`
	CODForm         *CODFormBlock      `json:"-"`
	BenefitsGrid    *BenefitsGridBlock `json:"-"`
	Reviews         *ReviewsBlock      `json:"-"`
	StickyFooterCTA *StickyFooterCTA   `json:"-"`
}

type rawBlockEnvelope struct {
	ID    string          `json:"id,omitempty"`
	Type  BlockType       `json:"type"`
	Props json.RawMessage `json:"props"`
}

// UnmarshalJSON decodes a Block from {"id":"...", "type":"...", "props":{...}}
// rejecting unknown fields inside both the envelope and the typed block props.
func (b *Block) UnmarshalJSON(data []byte) error {
	var env rawBlockEnvelope
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&env); err != nil {
		return fmt.Errorf("decode block envelope: %w", err)
	}

	b.ID = strings.TrimSpace(env.ID)
	b.Type = env.Type
	b.Hero = nil
	b.OfferPacks = nil
	b.CODForm = nil
	b.BenefitsGrid = nil
	b.Reviews = nil
	b.StickyFooterCTA = nil

	if len(bytes.TrimSpace(env.Props)) == 0 || bytes.Equal(bytes.TrimSpace(env.Props), []byte("null")) {
		return fmt.Errorf("block %q requires a non-null props object", env.Type)
	}

	switch env.Type {
	case BlockTypeHero:
		var p HeroBlock
		if err := decodeStrictJSON(env.Props, &p); err != nil {
			return fmt.Errorf("decode hero props: %w", err)
		}
		b.Hero = &p
	case BlockTypeOfferPacks:
		var p OfferPacksBlock
		if err := decodeStrictJSON(env.Props, &p); err != nil {
			return fmt.Errorf("decode offer_packs props: %w", err)
		}
		b.OfferPacks = &p
	case BlockTypeCODForm:
		var p CODFormBlock
		if err := decodeStrictJSON(env.Props, &p); err != nil {
			return fmt.Errorf("decode cod_form props: %w", err)
		}
		b.CODForm = &p
	case BlockTypeBenefitsGrid:
		var p BenefitsGridBlock
		if err := decodeStrictJSON(env.Props, &p); err != nil {
			return fmt.Errorf("decode benefits_grid props: %w", err)
		}
		b.BenefitsGrid = &p
	case BlockTypeReviews:
		var p ReviewsBlock
		if err := decodeStrictJSON(env.Props, &p); err != nil {
			return fmt.Errorf("decode reviews props: %w", err)
		}
		b.Reviews = &p
	case BlockTypeStickyFooterCTA:
		var p StickyFooterCTA
		if err := decodeStrictJSON(env.Props, &p); err != nil {
			return fmt.Errorf("decode sticky_footer_cta props: %w", err)
		}
		b.StickyFooterCTA = &p
	default:
		return fmt.Errorf("unsupported block type %q", env.Type)
	}

	return nil
}

// MarshalJSON encodes a Block in the canonical {"id":"...", "type":"...", "props":{...}} format.
func (b Block) MarshalJSON() ([]byte, error) {
	var props any
	switch b.Type {
	case BlockTypeHero:
		props = b.Hero
	case BlockTypeOfferPacks:
		props = b.OfferPacks
	case BlockTypeCODForm:
		props = b.CODForm
	case BlockTypeBenefitsGrid:
		props = b.BenefitsGrid
	case BlockTypeReviews:
		props = b.Reviews
	case BlockTypeStickyFooterCTA:
		props = b.StickyFooterCTA
	default:
		return nil, fmt.Errorf("unsupported block type %q", b.Type)
	}
	if props == nil {
		return nil, fmt.Errorf("block %q has nil props", b.Type)
	}

	type marshalEnvelope struct {
		ID    string    `json:"id,omitempty"`
		Type  BlockType `json:"type"`
		Props any       `json:"props"`
	}
	return json.Marshal(marshalEnvelope{
		ID:    b.ID,
		Type:  b.Type,
		Props: props,
	})
}

func decodeStrictJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}

// HeroBlock renders the above-the-fold product hero section.
type HeroBlock struct {
	Badge             string `json:"badge,omitempty"`
	Headline          string `json:"headline"`
	Subheadline       string `json:"subheadline,omitempty"`
	ImageURL          string `json:"image_url"`
	ImageAlt          string `json:"image_alt,omitempty"`
	PriceDZD          int64  `json:"price_dzd"`
	CompareAtPriceDZD int64  `json:"compare_at_price_dzd,omitempty"`
	CTALabel          string `json:"cta_label"`
	CTATarget         string `json:"cta_target,omitempty"`
}

// OfferPacksBlock renders tiered bundle offers (e.g. 1 unit, 2 units, 3 units).
type OfferPacksBlock struct {
	Title    string      `json:"title"`
	Subtitle string      `json:"subtitle,omitempty"`
	Packs    []OfferPack `json:"packs"`
}

// OfferPack is a single selectable offer tier inside OfferPacksBlock.
type OfferPack struct {
	ID                string `json:"id"`
	Label             string `json:"label"`
	Quantity          int    `json:"quantity"`
	PriceDZD          int64  `json:"price_dzd"`
	CompareAtPriceDZD int64  `json:"compare_at_price_dzd,omitempty"`
	Badge             string `json:"badge,omitempty"`
	FreeShipping      bool   `json:"free_shipping,omitempty"`
	IsDefault         bool   `json:"is_default,omitempty"`
}

// CODFormBlock renders the Algerian Cash-On-Delivery order form (58 wilayas, home/stop-desk).
type CODFormBlock struct {
	AnchorID        string   `json:"anchor_id,omitempty"`
	Title           string   `json:"title"`
	Subtitle        string   `json:"subtitle,omitempty"`
	SubmitLabel     string   `json:"submit_label"`
	UnitPriceDZD    int64    `json:"unit_price_dzd"`
	Variants        []string `json:"variants,omitempty"`
	EnableStopDesk  bool     `json:"enable_stop_desk"`
	ShowQuantity    bool     `json:"show_quantity"`
	ReassuranceText string   `json:"reassurance_text,omitempty"`
	ActionURL       string   `json:"action_url,omitempty"`
}

// BenefitsGridBlock renders a grid of product or delivery value propositions.
type BenefitsGridBlock struct {
	Title    string        `json:"title"`
	Subtitle string        `json:"subtitle,omitempty"`
	Items    []BenefitItem `json:"items"`
}

// BenefitItem is a single value proposition card inside BenefitsGridBlock.
type BenefitItem struct {
	Icon        string `json:"icon,omitempty"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
}

// ReviewsBlock renders customer testimonials and aggregate ratings.
type ReviewsBlock struct {
	Title         string       `json:"title"`
	AverageRating float64      `json:"average_rating,omitempty"`
	TotalReviews  int          `json:"total_reviews,omitempty"`
	Items         []ReviewItem `json:"items"`
}

// ReviewItem is a single customer review card inside ReviewsBlock.
type ReviewItem struct {
	Author   string `json:"author"`
	Wilaya   string `json:"wilaya,omitempty"`
	Rating   int    `json:"rating"`
	Comment  string `json:"comment"`
	Verified bool   `json:"verified,omitempty"`
}

// StickyFooterCTA renders a fixed bottom call-to-action bar on mobile viewports.
type StickyFooterCTA struct {
	Label    string `json:"label"`
	PriceDZD int64  `json:"price_dzd,omitempty"`
	Subtext  string `json:"subtext,omitempty"`
	Target   string `json:"target,omitempty"`
}

// NormalizeHexColor validates and normalizes a #RGB or #RRGGBB hex string to uppercase #RRGGBB.
func NormalizeHexColor(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "#") {
		return "", fmt.Errorf("invalid hex color %q: must start with '#'", raw)
	}
	hexPart := s[1:]
	switch len(hexPart) {
	case 3:
		hexPart = string([]byte{
			hexPart[0], hexPart[0],
			hexPart[1], hexPart[1],
			hexPart[2], hexPart[2],
		})
	case 6:
	default:
		return "", fmt.Errorf("invalid hex color %q: expected #RGB or #RRGGBB", raw)
	}

	if _, err := strconv.ParseUint(hexPart, 16, 32); err != nil {
		return "", fmt.Errorf("invalid hex color %q: %w", raw, err)
	}
	return "#" + strings.ToUpper(hexPart), nil
}

// ComputeContrastYIQ calculates the accessible foreground color (--brand-on-primary)
// for a given background hex color using the standard YIQ luminance formula:
//
//	YIQ = ((R * 299) + (G * 587) + (B * 114)) / 1000
//
// Returns ContrastDarkHex (#111827) for light backgrounds (YIQ >= 128) and
// ContrastLightHex (#FFFFFF) for dark backgrounds (YIQ < 128).
func ComputeContrastYIQ(hexColor string) (string, error) {
	normalized, err := NormalizeHexColor(hexColor)
	if err != nil {
		return "", err
	}

	r, err := strconv.ParseUint(normalized[1:3], 16, 8)
	if err != nil {
		return "", errors.New("parse red channel")
	}
	g, err := strconv.ParseUint(normalized[3:5], 16, 8)
	if err != nil {
		return "", errors.New("parse green channel")
	}
	b, err := strconv.ParseUint(normalized[5:7], 16, 8)
	if err != nil {
		return "", errors.New("parse blue channel")
	}

	yiq := (int(r)*299 + int(g)*587 + int(b)*114) / 1000
	if yiq >= yiqContrastThreshold {
		return ContrastDarkHex, nil
	}
	return ContrastLightHex, nil
}
