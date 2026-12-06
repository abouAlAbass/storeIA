package sdui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

const (
	// MaxSchemaBytes caps the raw SDUI JSONB document size to protect VPS memory.
	MaxSchemaBytes = 256 << 10 // 256 KiB

	// MaxBlocksPerPage caps the number of blocks per storefront page.
	MaxBlocksPerPage = 20

	maxOfferPacks   = 6
	maxBenefitItems = 8
	maxReviewItems  = 12
	maxShortTextLen = 160
	maxLongTextLen  = 1000
)

var (
	// ErrInvalidSchema is returned when an SDUI JSON document fails structural or semantic validation.
	ErrInvalidSchema = errors.New("invalid sdui schema")

	anchorIDRegex = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)

	allowedBenefitIcons = map[string]struct{}{
		"":         {},
		"truck":    {},
		"shield":   {},
		"check":    {},
		"sparkles": {},
		"clock":    {},
		"phone":    {},
		"gift":     {},
		"star":     {},
	}
)

// Parse decodes a raw SDUI JSONB document into a PageSchema without applying
// default values or running semantic validation. Callers that need to merge
// store-level defaults before validation should call Parse, merge defaults,
// and then call Validate.
func Parse(raw []byte) (PageSchema, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return PageSchema{}, fmt.Errorf("%w: empty payload", ErrInvalidSchema)
	}
	if len(trimmed) > MaxSchemaBytes {
		return PageSchema{}, fmt.Errorf("%w: payload exceeds %d bytes", ErrInvalidSchema, MaxSchemaBytes)
	}

	var schema PageSchema
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&schema); err != nil {
		return PageSchema{}, fmt.Errorf("%w: %v", ErrInvalidSchema, err)
	}
	return schema, nil
}

// ParseAndValidate decodes a raw SDUI JSONB document, applies defaults and automatic
// YIQ contrast computation (--brand-on-primary), and validates all blocks strictly.
func ParseAndValidate(raw []byte) (PageSchema, error) {
	schema, err := Parse(raw)
	if err != nil {
		return PageSchema{}, err
	}
	if err := Validate(&schema); err != nil {
		return PageSchema{}, err
	}
	return schema, nil
}

// Validate normalizes defaults, computes --brand-on-primary via YIQ contrast,
// and validates the PageSchema and all of its MVP blocks.
func Validate(schema *PageSchema) error {
	if schema == nil {
		return fmt.Errorf("%w: schema is nil", ErrInvalidSchema)
	}

	var errs []error

	if schema.SchemaVersion != CurrentSchemaVersion {
		errs = append(errs, fmt.Errorf("schema_version must be %d, got %d", CurrentSchemaVersion, schema.SchemaVersion))
	}

	schema.Locale = strings.ToLower(strings.TrimSpace(schema.Locale))
	if schema.Locale == "" {
		schema.Locale = DefaultLocale
	}
	if schema.Locale != "ar" && schema.Locale != "fr" {
		errs = append(errs, fmt.Errorf("locale must be 'ar' or 'fr', got %q", schema.Locale))
	}

	schema.Currency = strings.ToUpper(strings.TrimSpace(schema.Currency))
	if schema.Currency == "" {
		schema.Currency = DefaultCurrency
	}
	if len(schema.Currency) != 3 {
		errs = append(errs, fmt.Errorf("currency must be a 3-letter ISO code, got %q", schema.Currency))
	}

	if err := validateAndNormalizeTheme(&schema.Theme); err != nil {
		errs = append(errs, err)
	}

	if err := validateSEO(&schema.SEO); err != nil {
		errs = append(errs, err)
	}

	if len(schema.Blocks) == 0 {
		errs = append(errs, errors.New("blocks must contain at least 1 block"))
	} else if len(schema.Blocks) > MaxBlocksPerPage {
		errs = append(errs, fmt.Errorf("blocks cannot exceed %d items", MaxBlocksPerPage))
	}

	for i := range schema.Blocks {
		if err := validateBlock(i, &schema.Blocks[i]); err != nil {
			errs = append(errs, err)
		}
	}

	if len(errs) > 0 {
		return fmt.Errorf("%w: %w", ErrInvalidSchema, errors.Join(errs...))
	}
	return nil
}

func validateAndNormalizeTheme(theme *Theme) error {
	var errs []error

	if strings.TrimSpace(theme.BrandPrimary) == "" {
		theme.BrandPrimary = DefaultBrandPrimary
	}
	primary, err := NormalizeHexColor(theme.BrandPrimary)
	if err != nil {
		errs = append(errs, fmt.Errorf("theme.brand_primary: %w", err))
	} else {
		theme.BrandPrimary = primary
		onPrimary, contrastErr := ComputeContrastYIQ(primary)
		if contrastErr != nil {
			errs = append(errs, fmt.Errorf("theme.brand_on_primary: %w", contrastErr))
		} else {
			theme.BrandOnPrimary = onPrimary
		}
	}

	if strings.TrimSpace(theme.BrandSurface) == "" {
		theme.BrandSurface = DefaultBrandSurface
	}
	surface, err := NormalizeHexColor(theme.BrandSurface)
	if err != nil {
		errs = append(errs, fmt.Errorf("theme.brand_surface: %w", err))
	} else {
		theme.BrandSurface = surface
	}

	return errors.Join(errs...)
}

func validateSEO(seo *SEO) error {
	var errs []error
	seo.Title = strings.TrimSpace(seo.Title)
	seo.Description = strings.TrimSpace(seo.Description)
	seo.OGImageURL = strings.TrimSpace(seo.OGImageURL)

	if len(seo.Title) > maxShortTextLen {
		errs = append(errs, fmt.Errorf("seo.title exceeds %d characters", maxShortTextLen))
	}
	if len(seo.Description) > 320 {
		errs = append(errs, errors.New("seo.description exceeds 320 characters"))
	}
	if seo.OGImageURL != "" {
		if err := validateSafeMediaURL(seo.OGImageURL); err != nil {
			errs = append(errs, fmt.Errorf("seo.og_image_url: %w", err))
		}
	}
	return errors.Join(errs...)
}

func validateBlock(index int, b *Block) error {
	prefix := fmt.Sprintf("blocks[%d](%s)", index, b.Type)
	switch b.Type {
	case BlockTypeHero:
		if b.Hero == nil {
			return fmt.Errorf("%s: missing hero props", prefix)
		}
		return validateHeroBlock(prefix, b.Hero)
	case BlockTypeOfferPacks:
		if b.OfferPacks == nil {
			return fmt.Errorf("%s: missing offer_packs props", prefix)
		}
		return validateOfferPacksBlock(prefix, b.OfferPacks)
	case BlockTypeCODForm:
		if b.CODForm == nil {
			return fmt.Errorf("%s: missing cod_form props", prefix)
		}
		return validateCODFormBlock(prefix, b.CODForm)
	case BlockTypeBenefitsGrid:
		if b.BenefitsGrid == nil {
			return fmt.Errorf("%s: missing benefits_grid props", prefix)
		}
		return validateBenefitsGridBlock(prefix, b.BenefitsGrid)
	case BlockTypeReviews:
		if b.Reviews == nil {
			return fmt.Errorf("%s: missing reviews props", prefix)
		}
		return validateReviewsBlock(prefix, b.Reviews)
	case BlockTypeStickyFooterCTA:
		if b.StickyFooterCTA == nil {
			return fmt.Errorf("%s: missing sticky_footer_cta props", prefix)
		}
		return validateStickyFooterCTA(prefix, b.StickyFooterCTA)
	default:
		return fmt.Errorf("%s: unsupported block type", prefix)
	}
}

func validateHeroBlock(prefix string, h *HeroBlock) error {
	var errs []error
	h.Badge = strings.TrimSpace(h.Badge)
	h.Headline = strings.TrimSpace(h.Headline)
	h.Subheadline = strings.TrimSpace(h.Subheadline)
	h.ImageURL = strings.TrimSpace(h.ImageURL)
	h.ImageAlt = strings.TrimSpace(h.ImageAlt)
	h.CTALabel = strings.TrimSpace(h.CTALabel)
	h.CTATarget = strings.TrimSpace(h.CTATarget)

	if h.Headline == "" || len(h.Headline) > maxShortTextLen {
		errs = append(errs, fmt.Errorf("%s.headline is required and must be <= %d chars", prefix, maxShortTextLen))
	}
	if len(h.Subheadline) > maxLongTextLen {
		errs = append(errs, fmt.Errorf("%s.subheadline exceeds %d chars", prefix, maxLongTextLen))
	}
	if len(h.Badge) > 64 {
		errs = append(errs, fmt.Errorf("%s.badge exceeds 64 chars", prefix))
	}
	if err := validateSafeMediaURL(h.ImageURL); err != nil {
		errs = append(errs, fmt.Errorf("%s.image_url: %w", prefix, err))
	}
	if h.ImageAlt == "" {
		h.ImageAlt = h.Headline
	}
	if h.PriceDZD < 0 {
		errs = append(errs, fmt.Errorf("%s.price_dzd must be >= 0", prefix))
	}
	if h.CompareAtPriceDZD < 0 {
		errs = append(errs, fmt.Errorf("%s.compare_at_price_dzd must be >= 0", prefix))
	}
	if h.CTALabel == "" || len(h.CTALabel) > 80 {
		errs = append(errs, fmt.Errorf("%s.cta_label is required and must be <= 80 chars", prefix))
	}
	if h.CTATarget == "" {
		h.CTATarget = DefaultCODAnchor
	}
	if err := validateSafeAnchor(h.CTATarget); err != nil {
		errs = append(errs, fmt.Errorf("%s.cta_target: %w", prefix, err))
	}
	return errors.Join(errs...)
}

func validateOfferPacksBlock(prefix string, o *OfferPacksBlock) error {
	var errs []error
	o.Title = strings.TrimSpace(o.Title)
	o.Subtitle = strings.TrimSpace(o.Subtitle)

	if o.Title == "" || len(o.Title) > maxShortTextLen {
		errs = append(errs, fmt.Errorf("%s.title is required and must be <= %d chars", prefix, maxShortTextLen))
	}
	if len(o.Packs) == 0 || len(o.Packs) > maxOfferPacks {
		errs = append(errs, fmt.Errorf("%s.packs must contain between 1 and %d items", prefix, maxOfferPacks))
	}

	seenIDs := make(map[string]struct{}, len(o.Packs))
	hasDefault := false
	for i := range o.Packs {
		p := &o.Packs[i]
		p.ID = strings.TrimSpace(p.ID)
		p.Label = strings.TrimSpace(p.Label)
		p.Badge = strings.TrimSpace(p.Badge)

		if p.ID == "" {
			errs = append(errs, fmt.Errorf("%s.packs[%d].id is required", prefix, i))
		} else if _, dup := seenIDs[p.ID]; dup {
			errs = append(errs, fmt.Errorf("%s.packs[%d].id %q is duplicated", prefix, i, p.ID))
		} else {
			seenIDs[p.ID] = struct{}{}
		}
		if p.Label == "" || len(p.Label) > 100 {
			errs = append(errs, fmt.Errorf("%s.packs[%d].label is required and must be <= 100 chars", prefix, i))
		}
		if p.Quantity < 1 || p.Quantity > 100 {
			errs = append(errs, fmt.Errorf("%s.packs[%d].quantity must be between 1 and 100", prefix, i))
		}
		if p.PriceDZD < 0 {
			errs = append(errs, fmt.Errorf("%s.packs[%d].price_dzd must be >= 0", prefix, i))
		}
		if p.CompareAtPriceDZD < 0 {
			errs = append(errs, fmt.Errorf("%s.packs[%d].compare_at_price_dzd must be >= 0", prefix, i))
		}
		if p.IsDefault {
			hasDefault = true
		}
	}
	if len(o.Packs) > 0 && !hasDefault {
		o.Packs[0].IsDefault = true
	}
	return errors.Join(errs...)
}

func validateCODFormBlock(prefix string, c *CODFormBlock) error {
	var errs []error
	c.AnchorID = strings.TrimSpace(c.AnchorID)
	c.Title = strings.TrimSpace(c.Title)
	c.Subtitle = strings.TrimSpace(c.Subtitle)
	c.SubmitLabel = strings.TrimSpace(c.SubmitLabel)
	c.ReassuranceText = strings.TrimSpace(c.ReassuranceText)
	c.ActionURL = strings.TrimSpace(c.ActionURL)

	if c.AnchorID == "" {
		c.AnchorID = "cod-form"
	}
	if !anchorIDRegex.MatchString(c.AnchorID) {
		errs = append(errs, fmt.Errorf("%s.anchor_id %q is invalid", prefix, c.AnchorID))
	}
	if c.Title == "" || len(c.Title) > maxShortTextLen {
		errs = append(errs, fmt.Errorf("%s.title is required and must be <= %d chars", prefix, maxShortTextLen))
	}
	if c.SubmitLabel == "" || len(c.SubmitLabel) > 80 {
		errs = append(errs, fmt.Errorf("%s.submit_label is required and must be <= 80 chars", prefix))
	}
	if c.UnitPriceDZD < 0 {
		errs = append(errs, fmt.Errorf("%s.unit_price_dzd must be >= 0", prefix))
	}
	if c.ActionURL == "" {
		c.ActionURL = DefaultCODActionURL
	}
	if !strings.HasPrefix(c.ActionURL, "/") || strings.HasPrefix(c.ActionURL, "//") {
		errs = append(errs, fmt.Errorf("%s.action_url must be a relative path starting with '/'", prefix))
	}
	if len(c.Variants) > 12 {
		errs = append(errs, fmt.Errorf("%s.variants cannot exceed 12 items", prefix))
	}
	for i := range c.Variants {
		c.Variants[i] = strings.TrimSpace(c.Variants[i])
		if c.Variants[i] == "" || len(c.Variants[i]) > 60 {
			errs = append(errs, fmt.Errorf("%s.variants[%d] must be between 1 and 60 chars", prefix, i))
		}
	}
	return errors.Join(errs...)
}

func validateBenefitsGridBlock(prefix string, g *BenefitsGridBlock) error {
	var errs []error
	g.Title = strings.TrimSpace(g.Title)
	g.Subtitle = strings.TrimSpace(g.Subtitle)

	if g.Title == "" || len(g.Title) > maxShortTextLen {
		errs = append(errs, fmt.Errorf("%s.title is required and must be <= %d chars", prefix, maxShortTextLen))
	}
	if len(g.Items) == 0 || len(g.Items) > maxBenefitItems {
		errs = append(errs, fmt.Errorf("%s.items must contain between 1 and %d items", prefix, maxBenefitItems))
	}
	for i := range g.Items {
		it := &g.Items[i]
		it.Icon = strings.ToLower(strings.TrimSpace(it.Icon))
		it.Title = strings.TrimSpace(it.Title)
		it.Description = strings.TrimSpace(it.Description)

		if _, ok := allowedBenefitIcons[it.Icon]; !ok {
			errs = append(errs, fmt.Errorf("%s.items[%d].icon %q is not supported", prefix, i, it.Icon))
		}
		if it.Title == "" || len(it.Title) > 100 {
			errs = append(errs, fmt.Errorf("%s.items[%d].title is required and must be <= 100 chars", prefix, i))
		}
		if len(it.Description) > 300 {
			errs = append(errs, fmt.Errorf("%s.items[%d].description exceeds 300 chars", prefix, i))
		}
	}
	return errors.Join(errs...)
}

func validateReviewsBlock(prefix string, r *ReviewsBlock) error {
	var errs []error
	r.Title = strings.TrimSpace(r.Title)

	if r.Title == "" || len(r.Title) > maxShortTextLen {
		errs = append(errs, fmt.Errorf("%s.title is required and must be <= %d chars", prefix, maxShortTextLen))
	}
	if r.AverageRating < 0 || r.AverageRating > 5 {
		errs = append(errs, fmt.Errorf("%s.average_rating must be between 0 and 5", prefix))
	}
	if r.TotalReviews < 0 {
		errs = append(errs, fmt.Errorf("%s.total_reviews must be >= 0", prefix))
	}
	if len(r.Items) == 0 || len(r.Items) > maxReviewItems {
		errs = append(errs, fmt.Errorf("%s.items must contain between 1 and %d items", prefix, maxReviewItems))
	}
	for i := range r.Items {
		it := &r.Items[i]
		it.Author = strings.TrimSpace(it.Author)
		it.Wilaya = strings.TrimSpace(it.Wilaya)
		it.Comment = strings.TrimSpace(it.Comment)

		if it.Author == "" || len(it.Author) > 80 {
			errs = append(errs, fmt.Errorf("%s.items[%d].author is required and must be <= 80 chars", prefix, i))
		}
		if it.Rating < 1 || it.Rating > 5 {
			errs = append(errs, fmt.Errorf("%s.items[%d].rating must be between 1 and 5", prefix, i))
		}
		if it.Comment == "" || len(it.Comment) > 500 {
			errs = append(errs, fmt.Errorf("%s.items[%d].comment is required and must be <= 500 chars", prefix, i))
		}
	}
	return errors.Join(errs...)
}

func validateStickyFooterCTA(prefix string, s *StickyFooterCTA) error {
	var errs []error
	s.Label = strings.TrimSpace(s.Label)
	s.Subtext = strings.TrimSpace(s.Subtext)
	s.Target = strings.TrimSpace(s.Target)

	if s.Label == "" || len(s.Label) > 80 {
		errs = append(errs, fmt.Errorf("%s.label is required and must be <= 80 chars", prefix))
	}
	if s.PriceDZD < 0 {
		errs = append(errs, fmt.Errorf("%s.price_dzd must be >= 0", prefix))
	}
	if len(s.Subtext) > 100 {
		errs = append(errs, fmt.Errorf("%s.subtext exceeds 100 chars", prefix))
	}
	if s.Target == "" {
		s.Target = DefaultCODAnchor
	}
	if err := validateSafeAnchor(s.Target); err != nil {
		errs = append(errs, fmt.Errorf("%s.target: %w", prefix, err))
	}
	return errors.Join(errs...)
}

func validateSafeMediaURL(raw string) error {
	if raw == "" {
		return errors.New("url is required")
	}
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("malformed url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "https" && scheme != "http") || u.Host == "" {
		return errors.New("url must use http://, https://, or a relative '/' path")
	}
	return nil
}

func validateSafeAnchor(raw string) error {
	if !strings.HasPrefix(raw, "#") {
		return errors.New("target must be an in-page anchor starting with '#'")
	}
	id := raw[1:]
	if !anchorIDRegex.MatchString(id) {
		return fmt.Errorf("invalid anchor target %q", raw)
	}
	return nil
}
