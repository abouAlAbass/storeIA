package middleware

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	// DefaultSessionCookieName is the HttpOnly Secure cookie carrying the seller JWT.
	DefaultSessionCookieName = "storestore_session"

	// DefaultSessionTTL is the default lifetime of a seller session JWT and cookie.
	DefaultSessionTTL = 24 * time.Hour

	// DefaultJWTIssuer identifies tokens issued by this service.
	DefaultJWTIssuer = "storestore"

	// MinJWTSecretLength enforces at least 256 bits of entropy for HS256 signing.
	MinJWTSecretLength = 32

	// Argon2id parameters tuned for OWASP compliance on low-memory VPS hosts:
	// 32 MiB RAM, 2 iterations, 1 thread.
	argon2MemoryKiB   uint32 = 32 * 1024
	argon2Iterations  uint32 = 2
	argon2Parallelism uint8  = 1
	argon2SaltLength         = 16
	argon2KeyLength   uint32 = 32

	// Safety upper bounds when verifying stored PHC hashes.
	maxArgon2MemoryKiB  uint32 = 256 * 1024
	maxArgon2Iterations uint32 = 10

	// maxConcurrentArgon2 caps concurrent Argon2id derivations to prevent OOM bursts.
	maxConcurrentArgon2 = 4
)

var (
	// ErrInvalidPasswordHash is returned when a stored Argon2id PHC string is malformed.
	ErrInvalidPasswordHash = errors.New("invalid argon2id password hash format")

	// ErrInvalidJWTSecret is returned when the JWT signing key is shorter than 32 bytes.
	ErrInvalidJWTSecret = errors.New("jwt secret must be at least 32 bytes")

	// ErrInvalidToken is returned when a JWT is malformed, tampered, or uses an unexpected algorithm.
	ErrInvalidToken = errors.New("invalid jwt token")

	// ErrTokenExpired is returned when a JWT's exp claim is in the past.
	ErrTokenExpired = errors.New("jwt token expired")

	argon2Sem = make(chan struct{}, maxConcurrentArgon2)
)

// HashPassword hashes a plaintext password using Argon2id and returns a PHC-encoded string.
func HashPassword(password string) (string, error) {
	if password == "" {
		return "", errors.New("password cannot be empty")
	}

	salt := make([]byte, argon2SaltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate argon2id salt: %w", err)
	}

	argon2Sem <- struct{}{}
	hash := argon2.IDKey([]byte(password), salt, argon2Iterations, argon2MemoryKiB, argon2Parallelism, argon2KeyLength)
	<-argon2Sem

	b64Salt := base64.RawStdEncoding.EncodeToString(salt)
	b64Hash := base64.RawStdEncoding.EncodeToString(hash)

	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argon2MemoryKiB, argon2Iterations, argon2Parallelism, b64Salt, b64Hash,
	), nil
}

// VerifyPassword verifies a plaintext password against an Argon2id PHC-encoded hash
// using constant-time comparison.
func VerifyPassword(password, encodedHash string) (bool, error) {
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return false, ErrInvalidPasswordHash
	}

	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, fmt.Errorf("%w: unsupported version", ErrInvalidPasswordHash)
	}

	var memory, iterations uint32
	var parallelism uint8
	if err := parseArgon2Params(parts[3], &memory, &iterations, &parallelism); err != nil {
		return false, err
	}
	if memory == 0 || memory > maxArgon2MemoryKiB || iterations == 0 || iterations > maxArgon2Iterations || parallelism == 0 {
		return false, fmt.Errorf("%w: parameters out of bounds", ErrInvalidPasswordHash)
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return false, fmt.Errorf("%w: invalid salt", ErrInvalidPasswordHash)
	}

	expectedHash, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(expectedHash) == 0 {
		return false, fmt.Errorf("%w: invalid hash", ErrInvalidPasswordHash)
	}

	argon2Sem <- struct{}{}
	computed := argon2.IDKey([]byte(password), salt, iterations, memory, parallelism, uint32(len(expectedHash)))
	<-argon2Sem

	return subtle.ConstantTimeCompare(computed, expectedHash) == 1, nil
}

func parseArgon2Params(s string, memory, iterations *uint32, parallelism *uint8) error {
	fields := strings.Split(s, ",")
	if len(fields) != 3 {
		return ErrInvalidPasswordHash
	}
	for _, f := range fields {
		kv := strings.SplitN(f, "=", 2)
		if len(kv) != 2 {
			return ErrInvalidPasswordHash
		}
		v, err := strconv.ParseUint(kv[1], 10, 32)
		if err != nil {
			return ErrInvalidPasswordHash
		}
		switch kv[0] {
		case "m":
			*memory = uint32(v)
		case "t":
			*iterations = uint32(v)
		case "p":
			if v > 255 {
				return ErrInvalidPasswordHash
			}
			*parallelism = uint8(v)
		default:
			return ErrInvalidPasswordHash
		}
	}
	return nil
}

// AuthClaims holds the authenticated seller session claims embedded in the JWT.
type AuthClaims struct {
	UserID    string `json:"sub"`
	TenantID  string `json:"tid"`
	Email     string `json:"email"`
	Role      string `json:"role"`
	Issuer    string `json:"iss"`
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp"`
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

var encodedHS256Header = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))

// JWTManager signs and verifies HS256 JWT tokens using Go's standard library.
type JWTManager struct {
	secret []byte
	ttl    time.Duration
	issuer string
	now    func() time.Time
}

// NewJWTManager constructs a JWTManager with a minimum 32-byte HS256 secret.
func NewJWTManager(secret []byte, ttl time.Duration, issuer string) (*JWTManager, error) {
	if len(secret) < MinJWTSecretLength {
		return nil, fmt.Errorf("%w: got %d bytes", ErrInvalidJWTSecret, len(secret))
	}
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	if strings.TrimSpace(issuer) == "" {
		issuer = DefaultJWTIssuer
	}

	secretCopy := make([]byte, len(secret))
	copy(secretCopy, secret)

	return &JWTManager{
		secret: secretCopy,
		ttl:    ttl,
		issuer: issuer,
		now:    time.Now,
	}, nil
}

// TTL returns the configured token lifetime.
func (m *JWTManager) TTL() time.Duration {
	return m.ttl
}

// Sign creates a signed HS256 JWT for the given claims.
func (m *JWTManager) Sign(claims AuthClaims) (string, error) {
	if strings.TrimSpace(claims.UserID) == "" || strings.TrimSpace(claims.TenantID) == "" {
		return "", errors.New("jwt claims require non-empty user_id and tenant_id")
	}

	now := m.now().UTC()
	claims.Issuer = m.issuer
	if claims.IssuedAt == 0 {
		claims.IssuedAt = now.Unix()
	}
	if claims.ExpiresAt == 0 {
		claims.ExpiresAt = now.Add(m.ttl).Unix()
	}

	payloadJSON, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("marshal jwt claims: %w", err)
	}

	signingInput := encodedHS256Header + "." + base64.RawURLEncoding.EncodeToString(payloadJSON)
	sig := m.signHS256(signingInput)
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// Verify validates signature, header algorithm, issuer, and expiration of a JWT.
func (m *JWTManager) Verify(token string) (AuthClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return AuthClaims{}, ErrInvalidToken
	}

	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return AuthClaims{}, ErrInvalidToken
	}
	var hdr jwtHeader
	if err := json.Unmarshal(headerBytes, &hdr); err != nil {
		return AuthClaims{}, ErrInvalidToken
	}
	if hdr.Alg != "HS256" || hdr.Typ != "JWT" {
		return AuthClaims{}, ErrInvalidToken
	}

	gotSig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return AuthClaims{}, ErrInvalidToken
	}
	expectedSig := m.signHS256(parts[0] + "." + parts[1])
	if !hmac.Equal(gotSig, expectedSig) {
		return AuthClaims{}, ErrInvalidToken
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return AuthClaims{}, ErrInvalidToken
	}
	var claims AuthClaims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return AuthClaims{}, ErrInvalidToken
	}

	if claims.Issuer != m.issuer || claims.UserID == "" || claims.TenantID == "" {
		return AuthClaims{}, ErrInvalidToken
	}
	if claims.ExpiresAt <= m.now().UTC().Unix() {
		return AuthClaims{}, ErrTokenExpired
	}

	return claims, nil
}

func (m *JWTManager) signHS256(signingInput string) []byte {
	mac := hmac.New(sha256.New, m.secret)
	_, _ = mac.Write([]byte(signingInput))
	return mac.Sum(nil)
}

// CookieConfig controls how the HttpOnly Secure JWT session cookie is emitted.
type CookieConfig struct {
	Name     string
	Domain   string
	Secure   bool
	SameSite http.SameSite
	TTL      time.Duration
}

// DefaultCookieConfig returns secure defaults for the JWT session cookie.
func DefaultCookieConfig(ttl time.Duration) CookieConfig {
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	return CookieConfig{
		Name:     DefaultSessionCookieName,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		TTL:      ttl,
	}
}

// SetSessionCookie writes the HttpOnly Secure JWT cookie to the HTTP response.
func SetSessionCookie(w http.ResponseWriter, token string, cfg CookieConfig) {
	name := cfg.Name
	if name == "" {
		name = DefaultSessionCookieName
	}
	sameSite := cfg.SameSite
	if sameSite == 0 {
		sameSite = http.SameSiteLaxMode
	}
	maxAge := int(cfg.TTL.Seconds())
	if maxAge <= 0 {
		maxAge = int(DefaultSessionTTL.Seconds())
	}

	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    token,
		Path:     "/",
		Domain:   cfg.Domain,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   cfg.Secure,
		SameSite: sameSite,
	})
}

// ClearSessionCookie expires the session cookie on the client.
func ClearSessionCookie(w http.ResponseWriter, cfg CookieConfig) {
	name := cfg.Name
	if name == "" {
		name = DefaultSessionCookieName
	}
	sameSite := cfg.SameSite
	if sameSite == 0 {
		sameSite = http.SameSiteLaxMode
	}

	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		Domain:   cfg.Domain,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		Secure:   cfg.Secure,
		SameSite: sameSite,
	})
}

type authContextKey struct{}

// WithAuth returns a derived context carrying authenticated seller claims.
func WithAuth(ctx context.Context, claims AuthClaims) context.Context {
	return context.WithValue(ctx, authContextKey{}, claims)
}

// AuthFromContext extracts authenticated seller claims from ctx.
func AuthFromContext(ctx context.Context) (AuthClaims, bool) {
	claims, ok := ctx.Value(authContextKey{}).(AuthClaims)
	if !ok || claims.UserID == "" || claims.TenantID == "" {
		return AuthClaims{}, false
	}
	return claims, true
}

// RequireAuth validates the HttpOnly JWT session cookie, enforces tenant isolation
// when a tenant is already present in the request context, and injects AuthClaims
// (and TenantInfo if absent) into context.Context.
func RequireAuth(jwtMgr *JWTManager, cookieName string, logger *slog.Logger) func(http.Handler) http.Handler {
	if cookieName == "" {
		cookieName = DefaultSessionCookieName
	}
	if logger == nil {
		logger = slog.Default()
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if jwtMgr == nil {
				logger.ErrorContext(r.Context(), "jwt manager not configured")
				writeJSONError(w, http.StatusInternalServerError, "authentication unavailable")
				return
			}

			cookie, err := r.Cookie(cookieName)
			if err != nil || strings.TrimSpace(cookie.Value) == "" {
				writeJSONError(w, http.StatusUnauthorized, "authentication required")
				return
			}

			claims, err := jwtMgr.Verify(cookie.Value)
			if err != nil {
				logger.WarnContext(r.Context(), "rejected invalid session token",
					slog.String("error", err.Error()),
				)
				writeJSONError(w, http.StatusUnauthorized, "invalid or expired session")
				return
			}

			// Enforce strict tenant isolation if Host-based tenant middleware ran earlier.
			if tenant, hasTenant := TenantFromContext(r.Context()); hasTenant {
				if tenant.TenantID != claims.TenantID {
					logger.WarnContext(r.Context(), "cross-tenant session rejected",
						slog.String("host_tenant_id", tenant.TenantID),
						slog.String("token_tenant_id", claims.TenantID),
						slog.String("user_id", claims.UserID),
					)
					writeJSONError(w, http.StatusForbidden, "tenant mismatch")
					return
				}
			}

			ctx := WithAuth(r.Context(), claims)
			if _, hasTenant := TenantFromContext(ctx); !hasTenant {
				ctx = WithTenant(ctx, TenantInfo{TenantID: claims.TenantID})
			}

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
