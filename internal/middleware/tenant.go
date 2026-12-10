package middleware

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// MaxTenantCacheBytes enforces the 25 MiB hard ceiling on the tenant LRU cache.
	MaxTenantCacheBytes int64 = 25 * 1024 * 1024

	// DefaultTenantCacheTTL is how long a resolved host -> tenant mapping stays cached.
	DefaultTenantCacheTTL = 5 * time.Minute

	// estimatedEntryOverhead accounts for map bucket, list.Element, and struct headers.
	estimatedEntryOverhead int64 = 160

	minSubdomainLen = 2
	maxSubdomainLen = 63
)

var (
	// ErrTenantNotFound is returned by a TenantResolver when no tenant matches the subdomain.
	ErrTenantNotFound = errors.New("tenant not found")

	// ErrInvalidSubdomain is returned when a subdomain has invalid DNS syntax or length.
	ErrInvalidSubdomain = errors.New("invalid subdomain")

	// ErrReservedSubdomain is returned when a subdomain is reserved by the platform.
	ErrReservedSubdomain = errors.New("reserved subdomain")
)

// reservedSubdomains lists platform-reserved subdomains that cannot be claimed by tenants.
var reservedSubdomains = map[string]struct{}{
	"www":       {},
	"api":       {},
	"app":       {},
	"admin":     {},
	"dashboard": {},
	"auth":      {},
	"login":     {},
	"register":  {},
	"signup":    {},
	"static":    {},
	"cdn":       {},
	"assets":    {},
	"media":     {},
	"files":     {},
	"img":       {},
	"images":    {},
	"mail":      {},
	"email":     {},
	"smtp":      {},
	"imap":      {},
	"pop":       {},
	"ftp":       {},
	"ns1":       {},
	"ns2":       {},
	"dns":       {},
	"status":    {},
	"health":    {},
	"docs":      {},
	"help":      {},
	"support":   {},
	"billing":   {},
	"pay":       {},
	"payment":   {},
	"payments":  {},
	"checkout":  {},
	"webhook":   {},
	"webhooks":  {},
	"internal":  {},
	"system":    {},
	"root":      {},
	"localhost": {},
	"staging":   {},
	"stage":     {},
	"dev":       {},
	"test":      {},
	"demo":      {},
	"store":     {},
	"stores":    {},
	"shop":      {},
	"m":         {},
	"mobile":    {},
	"blog":      {},
	"portal":    {},
	"console":   {},
}

// TenantInfo is the resolved tenant metadata injected into request contexts.
type TenantInfo struct {
	TenantID string
	Slug     string
	Status   string
	Host     string
}

// TenantResolver resolves a tenant by its validated subdomain slug.
type TenantResolver interface {
	ResolveBySubdomain(ctx context.Context, subdomain string) (TenantInfo, error)
}

type tenantContextKey struct{}

// WithTenant returns a derived context carrying the resolved TenantInfo.
func WithTenant(ctx context.Context, info TenantInfo) context.Context {
	return context.WithValue(ctx, tenantContextKey{}, info)
}

// TenantFromContext extracts the resolved TenantInfo from ctx.
func TenantFromContext(ctx context.Context) (TenantInfo, bool) {
	info, ok := ctx.Value(tenantContextKey{}).(TenantInfo)
	if !ok || info.TenantID == "" {
		return TenantInfo{}, false
	}
	return info, true
}

// TenantIDFromContext extracts the resolved tenant UUID from ctx.
func TenantIDFromContext(ctx context.Context) (string, bool) {
	info, ok := TenantFromContext(ctx)
	if !ok {
		return "", false
	}
	return info.TenantID, true
}

// IsReservedSubdomain reports whether sub is reserved by the platform.
func IsReservedSubdomain(sub string) bool {
	_, ok := reservedSubdomains[strings.ToLower(strings.TrimSpace(sub))]
	return ok
}

// ValidateSubdomain validates DNS label syntax and rejects reserved platform subdomains.
func ValidateSubdomain(raw string) (string, error) {
	sub := strings.ToLower(strings.TrimSpace(raw))
	if len(sub) < minSubdomainLen || len(sub) > maxSubdomainLen {
		return "", fmt.Errorf("%w: length must be between %d and %d characters", ErrInvalidSubdomain, minSubdomainLen, maxSubdomainLen)
	}
	if sub[0] == '-' || sub[len(sub)-1] == '-' {
		return "", fmt.Errorf("%w: cannot start or end with a hyphen", ErrInvalidSubdomain)
	}
	for i := 0; i < len(sub); i++ {
		c := sub[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isDigit && c != '-' {
			return "", fmt.Errorf("%w: contains invalid character %q", ErrInvalidSubdomain, c)
		}
	}
	if IsReservedSubdomain(sub) {
		return "", fmt.Errorf("%w: %q is reserved", ErrReservedSubdomain, sub)
	}
	return sub, nil
}

// ExtractSubdomain parses an HTTP Host header against baseDomain (e.g. "domaine.dz")
// and returns the validated single-level subdomain (e.g. "boutique" for "boutique.domaine.dz").
func ExtractSubdomain(rawHost, baseDomain string) (string, error) {
	host := normalizeHost(rawHost)
	base := normalizeHost(baseDomain)
	if host == "" || base == "" {
		return "", fmt.Errorf("%w: empty host or base domain", ErrInvalidSubdomain)
	}
	if net.ParseIP(host) != nil {
		return "", fmt.Errorf("%w: ip address host is not allowed", ErrInvalidSubdomain)
	}

	suffix := "." + base
	if !strings.HasSuffix(host, suffix) {
		return "", fmt.Errorf("%w: host %q does not belong to base domain %q", ErrInvalidSubdomain, host, base)
	}

	sub := strings.TrimSuffix(host, suffix)
	if sub == "" || strings.Contains(sub, ".") {
		return "", fmt.Errorf("%w: multi-level or empty subdomain %q", ErrInvalidSubdomain, sub)
	}

	return ValidateSubdomain(sub)
}

func normalizeHost(raw string) string {
	h := strings.TrimSpace(raw)
	if h == "" {
		return ""
	}
	if strings.HasPrefix(h, "[") {
		if parsedHost, _, err := net.SplitHostPort(h); err == nil {
			h = parsedHost
		} else {
			h = strings.Trim(h, "[]")
		}
	} else if strings.Contains(h, ":") {
		if parsedHost, _, err := net.SplitHostPort(h); err == nil {
			h = parsedHost
		}
	}
	h = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
	return h
}

// PGXTenantResolver resolves tenants from the root PostgreSQL `tenants` table.
type PGXTenantResolver struct {
	pool *pgxpool.Pool
}

// NewPGXTenantResolver creates a TenantResolver backed by pgxpool.Pool.
func NewPGXTenantResolver(pool *pgxpool.Pool) *PGXTenantResolver {
	return &PGXTenantResolver{pool: pool}
}

// ResolveBySubdomain looks up a tenant by its unique slug.
func (r *PGXTenantResolver) ResolveBySubdomain(ctx context.Context, subdomain string) (TenantInfo, error) {
	if r == nil || r.pool == nil {
		return TenantInfo{}, errors.New("tenant resolver pool is nil")
	}

	var info TenantInfo
	err := r.pool.QueryRow(ctx,
		`SELECT id::text, slug, status FROM tenants WHERE slug = $1`,
		subdomain,
	).Scan(&info.TenantID, &info.Slug, &info.Status)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return TenantInfo{}, ErrTenantNotFound
		}
		return TenantInfo{}, fmt.Errorf("query tenant by slug %q: %w", subdomain, err)
	}

	return info, nil
}

// TenantLRUCache is a thread-safe, byte-bounded LRU cache with TTL for Host -> TenantInfo lookups.
type TenantLRUCache struct {
	mu           sync.Mutex
	maxBytes     int64
	currentBytes int64
	ttl          time.Duration
	now          func() time.Time
	list         *list.List
	entries      map[string]*list.Element
}

type tenantCacheItem struct {
	key       string
	info      TenantInfo
	expiresAt time.Time
	sizeBytes int64
}

// NewTenantLRUCache constructs a byte-bounded LRU cache.
// maxBytes is clamped to (0, MaxTenantCacheBytes] so it can never exceed 25 MiB.
func NewTenantLRUCache(maxBytes int64, ttl time.Duration) *TenantLRUCache {
	if maxBytes <= 0 || maxBytes > MaxTenantCacheBytes {
		maxBytes = MaxTenantCacheBytes
	}
	if ttl <= 0 {
		ttl = DefaultTenantCacheTTL
	}
	return &TenantLRUCache{
		maxBytes: maxBytes,
		ttl:      ttl,
		now:      time.Now,
		list:     list.New(),
		entries:  make(map[string]*list.Element),
	}
}

// Get retrieves a non-expired entry and promotes it to the most-recently-used position.
func (c *TenantLRUCache) Get(key string) (TenantInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	elem, ok := c.entries[key]
	if !ok {
		return TenantInfo{}, false
	}

	item := elem.Value.(*tenantCacheItem)
	if !c.now().Before(item.expiresAt) {
		c.removeElementLocked(elem)
		return TenantInfo{}, false
	}

	c.list.MoveToFront(elem)
	return item.info, true
}

// Set inserts or updates an entry and evicts least-recently-used entries to stay within maxBytes.
func (c *TenantLRUCache) Set(key string, info TenantInfo) {
	size := estimateTenantItemBytes(key, info)
	if size > c.maxBytes {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	expiresAt := c.now().Add(c.ttl)

	if elem, ok := c.entries[key]; ok {
		item := elem.Value.(*tenantCacheItem)
		c.currentBytes -= item.sizeBytes
		item.info = info
		item.expiresAt = expiresAt
		item.sizeBytes = size
		c.currentBytes += size
		c.list.MoveToFront(elem)
	} else {
		item := &tenantCacheItem{
			key:       key,
			info:      info,
			expiresAt: expiresAt,
			sizeBytes: size,
		}
		elem := c.list.PushFront(item)
		c.entries[key] = elem
		c.currentBytes += size
	}

	for c.currentBytes > c.maxBytes {
		oldest := c.list.Back()
		if oldest == nil {
			break
		}
		c.removeElementLocked(oldest)
	}
}

// Invalidate removes a key from the cache.
func (c *TenantLRUCache) Invalidate(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if elem, ok := c.entries[key]; ok {
		c.removeElementLocked(elem)
	}
}

// Bytes returns the current estimated memory usage in bytes.
func (c *TenantLRUCache) Bytes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.currentBytes
}

// Len returns the number of cached entries.
func (c *TenantLRUCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

func (c *TenantLRUCache) removeElementLocked(elem *list.Element) {
	item := elem.Value.(*tenantCacheItem)
	c.list.Remove(elem)
	delete(c.entries, item.key)
	c.currentBytes -= item.sizeBytes
	if c.currentBytes < 0 {
		c.currentBytes = 0
	}
}

func estimateTenantItemBytes(key string, info TenantInfo) int64 {
	return estimatedEntryOverhead +
		int64(len(key)) +
		int64(len(info.TenantID)) +
		int64(len(info.Slug)) +
		int64(len(info.Status)) +
		int64(len(info.Host))
}

// TenantMiddlewareConfig configures the Host-based tenant resolution middleware.
type TenantMiddlewareConfig struct {
	BaseDomain string
	Resolver   TenantResolver
	Cache      *TenantLRUCache
	Logger     *slog.Logger
}

// TenantMiddleware resolves the tenant from the HTTP Host header (e.g. boutique.domaine.dz),
// caches the result in a 25 MiB bounded LRU cache, rejects reserved subdomains,
// and injects TenantInfo into the request context.
func TenantMiddleware(cfg TenantMiddlewareConfig) func(http.Handler) http.Handler {
	return tenantMiddlewareWithExtractor(cfg, func(r *http.Request) (string, error) {
		return ExtractSubdomain(r.Host, cfg.BaseDomain)
	})
}

// TenantFromSlugMiddleware resolves the tenant from the {slug} chi URL parameter
// (e.g. /s/piassa on a single-domain deployment), reusing the same validation,
// 25 MiB LRU cache, and status checks as TenantMiddleware.
func TenantFromSlugMiddleware(cfg TenantMiddlewareConfig) func(http.Handler) http.Handler {
	return tenantMiddlewareWithExtractor(cfg, func(r *http.Request) (string, error) {
		return ValidateSubdomain(chi.URLParam(r, "slug"))
	})
}

func tenantMiddlewareWithExtractor(cfg TenantMiddlewareConfig, extract func(*http.Request) (string, error)) func(http.Handler) http.Handler {
	cache := cfg.Cache
	if cache == nil {
		cache = NewTenantLRUCache(MaxTenantCacheBytes, DefaultTenantCacheTTL)
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sub, err := extract(r)
			if err != nil {
				logger.WarnContext(r.Context(), "rejected tenant host",
					slog.String("host", r.Host),
					slog.String("path", r.URL.Path),
					slog.String("error", err.Error()),
				)
				if errors.Is(err, ErrReservedSubdomain) {
					writeJSONError(w, http.StatusForbidden, "reserved subdomain")
					return
				}
				writeJSONError(w, http.StatusBadRequest, "invalid tenant host")
				return
			}

			info, ok := cache.Get(sub)
			if !ok {
				if cfg.Resolver == nil {
					logger.ErrorContext(r.Context(), "tenant resolver not configured")
					writeJSONError(w, http.StatusInternalServerError, "tenant resolution unavailable")
					return
				}

				resolved, resolveErr := cfg.Resolver.ResolveBySubdomain(r.Context(), sub)
				if resolveErr != nil {
					if errors.Is(resolveErr, ErrTenantNotFound) {
						writeJSONError(w, http.StatusNotFound, "store not found")
						return
					}
					logger.ErrorContext(r.Context(), "failed to resolve tenant",
						slog.String("subdomain", sub),
						slog.String("error", resolveErr.Error()),
					)
					writeJSONError(w, http.StatusInternalServerError, "failed to resolve tenant")
					return
				}

				resolved.Host = normalizeHost(r.Host)
				cache.Set(sub, resolved)
				info = resolved
			}

			if info.Status != "active" && info.Status != "trial" {
				writeJSONError(w, http.StatusForbidden, "store is not active")
				return
			}

			ctx := WithTenant(r.Context(), info)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":%q}`, msg)
}
