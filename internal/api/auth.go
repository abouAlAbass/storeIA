package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"storestore/internal/db"
	"storestore/internal/middleware"
)

const (
	maxAuthBodyBytes = 16 << 10 // 16 KiB
	minPasswordLen   = 8
	maxPasswordLen   = 128
	pgUniqueViolCode = "23505"
)

var (
	// ErrConflict indicates a duplicate tenant slug, store subdomain, or email.
	ErrConflict = errors.New("resource already exists")

	// ErrNotFound indicates a tenant or user was not found.
	ErrNotFound = errors.New("resource not found")

	dzPhoneRegex = regexp.MustCompile(`^0[567][0-9]{8}$`)
)

// RegisterParams contains validated parameters for atomic tenant + user + store + DZ shipping creation.
type RegisterParams struct {
	Email         string
	PasswordHash  string
	FullName      string
	Phone         string
	StoreName     string
	Subdomain     string
	DefaultLocale string
	ShippingRates []ShippingRateDefault
}

// TenantSummary is the safe public representation of a tenant.
type TenantSummary struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Slug   string `json:"slug"`
	Plan   string `json:"plan"`
	Status string `json:"status"`
}

// UserSummary is the safe public representation of a user (never includes password_hash).
type UserSummary struct {
	ID       string `json:"id"`
	TenantID string `json:"tenant_id"`
	Email    string `json:"email"`
	FullName string `json:"full_name"`
	Role     string `json:"role"`
}

// StoreSummary is the safe public representation of a store (never includes encrypted API tokens).
type StoreSummary struct {
	ID            string `json:"id"`
	TenantID      string `json:"tenant_id"`
	Name          string `json:"name"`
	Subdomain     string `json:"subdomain"`
	DefaultLocale string `json:"default_locale"`
	Currency      string `json:"currency"`
}

// RegisterResult holds the created entities returned by AuthStore.RegisterTenant.
type RegisterResult struct {
	Tenant             TenantSummary `json:"tenant"`
	User               UserSummary   `json:"user"`
	Store              StoreSummary  `json:"store"`
	ShippingRatesCount int           `json:"shipping_rates_count"`
}

// UserAuthRecord holds credentials retrieved inside an RLS-scoped tenant transaction.
type UserAuthRecord struct {
	ID           string
	TenantID     string
	Email        string
	PasswordHash string
	FullName     string
	Role         string
	IsActive     bool
}

// AuthStore abstracts persistence operations for registration and login.
type AuthStore interface {
	RegisterTenant(ctx context.Context, params RegisterParams) (RegisterResult, error)
	FindTenantBySubdomain(ctx context.Context, subdomain string) (middleware.TenantInfo, error)
	AuthenticateUser(ctx context.Context, tenantID, email string) (UserAuthRecord, error)
	TouchUserLastLogin(ctx context.Context, tenantID, userID string) error
}

// PGXAuthStore implements AuthStore using pgxpool.Pool with strict PostgreSQL RLS enforcement.
type PGXAuthStore struct {
	pool *pgxpool.Pool
}

// NewPGXAuthStore constructs a PostgreSQL-backed AuthStore.
func NewPGXAuthStore(pool *pgxpool.Pool) *PGXAuthStore {
	return &PGXAuthStore{pool: pool}
}

// RegisterTenant atomically creates the tenant, scopes the transaction to the new tenant_id
// for RLS (`app.current_tenant_id`), creates the owner user, creates the store, and seeds
// the default 58-wilaya Algerian shipping rate table.
func (s *PGXAuthStore) RegisterTenant(ctx context.Context, params RegisterParams) (RegisterResult, error) {
	if s == nil || s.pool == nil {
		return RegisterResult{}, errors.New("auth store pool is nil")
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return RegisterResult{}, fmt.Errorf("begin register transaction: %w", err)
	}

	committed := false
	defer func() {
		if !committed {
			rbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = tx.Rollback(rbCtx)
		}
	}()

	var tenant TenantSummary
	err = tx.QueryRow(ctx,
		`INSERT INTO tenants (name, slug, plan, status)
		 VALUES ($1, $2, 'free', 'active')
		 RETURNING id::text, name, slug, plan, status`,
		params.StoreName, params.Subdomain,
	).Scan(&tenant.ID, &tenant.Name, &tenant.Slug, &tenant.Plan, &tenant.Status)
	if err != nil {
		if isUniqueViolation(err) {
			return RegisterResult{}, fmt.Errorf("%w: subdomain %q is already taken", ErrConflict, params.Subdomain)
		}
		return RegisterResult{}, fmt.Errorf("insert tenant: %w", err)
	}

	// Activate PostgreSQL Row Level Security scope for the newly created tenant.
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant_id', $1, true)`, tenant.ID); err != nil {
		return RegisterResult{}, fmt.Errorf("set local app.current_tenant_id: %w", err)
	}

	var phoneArg any
	if params.Phone != "" {
		phoneArg = params.Phone
	}

	var user UserSummary
	err = tx.QueryRow(ctx,
		`INSERT INTO users (tenant_id, email, password_hash, full_name, phone, role)
		 VALUES ($1, $2, $3, $4, $5, 'owner')
		 RETURNING id::text, tenant_id::text, email, full_name, role`,
		tenant.ID, params.Email, params.PasswordHash, params.FullName, phoneArg,
	).Scan(&user.ID, &user.TenantID, &user.Email, &user.FullName, &user.Role)
	if err != nil {
		if isUniqueViolation(err) {
			return RegisterResult{}, fmt.Errorf("%w: email is already registered", ErrConflict)
		}
		return RegisterResult{}, fmt.Errorf("insert owner user: %w", err)
	}

	var store StoreSummary
	err = tx.QueryRow(ctx,
		`INSERT INTO stores (
			tenant_id, name, subdomain, default_locale,
			brand_primary, brand_on_primary, brand_surface
		 )
		 VALUES ($1, $2, $3, $4, '#111827', '#FFFFFF', '#FFFFFF')
		 RETURNING id::text, tenant_id::text, name, subdomain, default_locale, currency`,
		tenant.ID, params.StoreName, params.Subdomain, params.DefaultLocale,
	).Scan(&store.ID, &store.TenantID, &store.Name, &store.Subdomain, &store.DefaultLocale, &store.Currency)
	if err != nil {
		if isUniqueViolation(err) {
			return RegisterResult{}, fmt.Errorf("%w: store subdomain %q is already taken", ErrConflict, params.Subdomain)
		}
		return RegisterResult{}, fmt.Errorf("insert store: %w", err)
	}

	rates := params.ShippingRates
	if len(rates) == 0 {
		rates = DefaultDZShippingRates()
	}

	batch := &pgx.Batch{}
	for _, r := range rates {
		batch.Queue(
			`INSERT INTO shipping_rates (
				tenant_id, store_id, wilaya_code, wilaya_name,
				home_fee_dzd, stop_desk_fee_dzd, is_active
			 )
			 VALUES ($1, $2, $3, $4, $5, $6, TRUE)`,
			tenant.ID, store.ID, r.WilayaCode, r.WilayaName, r.HomeFeeDZD, r.StopDeskFeeDZD,
		)
	}

	br := tx.SendBatch(ctx, batch)
	for range rates {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return RegisterResult{}, fmt.Errorf("seed default dz shipping rates: %w", err)
		}
	}
	if err := br.Close(); err != nil {
		return RegisterResult{}, fmt.Errorf("close shipping rates batch: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return RegisterResult{}, fmt.Errorf("commit register transaction: %w", err)
	}
	committed = true

	return RegisterResult{
		Tenant:             tenant,
		User:               user,
		Store:              store,
		ShippingRatesCount: len(rates),
	}, nil
}

// FindTenantBySubdomain resolves a tenant from the root `tenants` table by slug.
func (s *PGXAuthStore) FindTenantBySubdomain(ctx context.Context, subdomain string) (middleware.TenantInfo, error) {
	if s == nil || s.pool == nil {
		return middleware.TenantInfo{}, errors.New("auth store pool is nil")
	}

	var info middleware.TenantInfo
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, slug, status FROM tenants WHERE slug = $1`,
		subdomain,
	).Scan(&info.TenantID, &info.Slug, &info.Status)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return middleware.TenantInfo{}, ErrNotFound
		}
		return middleware.TenantInfo{}, fmt.Errorf("query tenant by slug: %w", err)
	}
	return info, nil
}

// AuthenticateUser fetches the user record inside a read-only RLS-scoped tenant transaction.
func (s *PGXAuthStore) AuthenticateUser(ctx context.Context, tenantID, email string) (UserAuthRecord, error) {
	var rec UserAuthRecord
	err := db.WithReadOnlyTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT id::text, tenant_id::text, email, password_hash, full_name, role, is_active
			 FROM users
			 WHERE tenant_id = $1 AND LOWER(email) = LOWER($2)`,
			tenantID, email,
		).Scan(&rec.ID, &rec.TenantID, &rec.Email, &rec.PasswordHash, &rec.FullName, &rec.Role, &rec.IsActive)
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return UserAuthRecord{}, ErrNotFound
		}
		return UserAuthRecord{}, fmt.Errorf("query user auth record: %w", err)
	}
	return rec, nil
}

// TouchUserLastLogin updates last_login_at inside an RLS-scoped tenant transaction.
func (s *PGXAuthStore) TouchUserLastLogin(ctx context.Context, tenantID, userID string) error {
	return db.WithTenantTx(ctx, s.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`UPDATE users SET last_login_at = now() WHERE tenant_id = $1 AND id = $2`,
			tenantID, userID,
		)
		return err
	})
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolCode
}

// AuthHandler serves /api/v1/auth/register and /api/v1/auth/login.
type AuthHandler struct {
	store  AuthStore
	jwtMgr *middleware.JWTManager
	cookie middleware.CookieConfig
	logger *slog.Logger
}

// NewAuthHandler constructs an AuthHandler with secure JWT cookie defaults.
func NewAuthHandler(store AuthStore, jwtMgr *middleware.JWTManager, cookieCfg middleware.CookieConfig, logger *slog.Logger) *AuthHandler {
	if logger == nil {
		logger = slog.Default()
	}
	if cookieCfg.Name == "" {
		cookieCfg.Name = middleware.DefaultSessionCookieName
	}
	if cookieCfg.TTL <= 0 && jwtMgr != nil {
		cookieCfg.TTL = jwtMgr.TTL()
	}
	return &AuthHandler{
		store:  store,
		jwtMgr: jwtMgr,
		cookie: cookieCfg,
		logger: logger,
	}
}

// Mount registers the authentication endpoints on the provided chi router.
func (h *AuthHandler) Mount(r chi.Router) {
	r.Post("/api/v1/auth/register", h.HandleRegister)
	r.Post("/api/v1/auth/login", h.HandleLogin)
}

type registerRequest struct {
	Email         string `json:"email"`
	Password      string `json:"password"`
	FullName      string `json:"full_name"`
	Phone         string `json:"phone"`
	StoreName     string `json:"store_name"`
	Subdomain     string `json:"subdomain"`
	DefaultLocale string `json:"default_locale"`
}

// HandleRegister creates a new tenant, owner user, store, and 58-wilaya default DZ shipping grid,
// then issues an HttpOnly Secure JWT session cookie.
func (h *AuthHandler) HandleRegister(w http.ResponseWriter, r *http.Request) {
	var req registerRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	email, err := normalizeAndValidateEmail(req.Email)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	if len(req.Password) < minPasswordLen || len(req.Password) > maxPasswordLen {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("password must be between %d and %d characters", minPasswordLen, maxPasswordLen),
		})
		return
	}

	storeName := strings.TrimSpace(req.StoreName)
	if storeName == "" || len(storeName) > 100 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "store_name is required and must be <= 100 characters"})
		return
	}

	subdomain, err := middleware.ValidateSubdomain(req.Subdomain)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	locale := strings.ToLower(strings.TrimSpace(req.DefaultLocale))
	if locale == "" {
		locale = "ar"
	}
	if locale != "ar" && locale != "fr" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "default_locale must be 'ar' or 'fr'"})
		return
	}

	phone := strings.TrimSpace(req.Phone)
	if phone != "" && !dzPhoneRegex.MatchString(phone) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "phone must match Algerian format 05/06/07XXXXXXXX"})
		return
	}

	passwordHash, err := middleware.HashPassword(req.Password)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "failed to hash password", slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
		return
	}

	result, err := h.store.RegisterTenant(r.Context(), RegisterParams{
		Email:         email,
		PasswordHash:  passwordHash,
		FullName:      strings.TrimSpace(req.FullName),
		Phone:         phone,
		StoreName:     storeName,
		Subdomain:     subdomain,
		DefaultLocale: locale,
		ShippingRates: DefaultDZShippingRates(),
	})
	if err != nil {
		if errors.Is(err, ErrConflict) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "subdomain or email already exists"})
			return
		}
		h.logger.ErrorContext(r.Context(), "register tenant failed",
			slog.String("subdomain", subdomain),
			slog.String("error", err.Error()),
		)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to register account"})
		return
	}

	token, err := h.jwtMgr.Sign(middleware.AuthClaims{
		UserID:   result.User.ID,
		TenantID: result.Tenant.ID,
		Email:    result.User.Email,
		Role:     result.User.Role,
	})
	if err != nil {
		h.logger.ErrorContext(r.Context(), "failed to sign session jwt", slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create session"})
		return
	}

	middleware.SetSessionCookie(w, token, h.cookie)
	writeJSON(w, http.StatusCreated, result)
}

type loginRequest struct {
	Subdomain string `json:"subdomain"`
	Email     string `json:"email"`
	Password  string `json:"password"`
}

type loginResponse struct {
	TenantID string      `json:"tenant_id"`
	User     UserSummary `json:"user"`
}

// HandleLogin authenticates a seller with Argon2id inside an RLS-scoped tenant transaction
// and issues an HttpOnly Secure JWT session cookie.
func (h *AuthHandler) HandleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	email, err := normalizeAndValidateEmail(req.Email)
	if err != nil || req.Password == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "valid email and password are required"})
		return
	}

	var tenant middleware.TenantInfo
	if ctxTenant, ok := middleware.TenantFromContext(r.Context()); ok {
		tenant = ctxTenant
	} else {
		sub, err := middleware.ValidateSubdomain(req.Subdomain)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "valid subdomain is required"})
			return
		}
		resolved, err := h.store.FindTenantBySubdomain(r.Context(), sub)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
				return
			}
			h.logger.ErrorContext(r.Context(), "login tenant lookup failed", slog.String("error", err.Error()))
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "authentication failed"})
			return
		}
		tenant = resolved
	}

	if tenant.Status != "" && tenant.Status != "active" && tenant.Status != "trial" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "tenant account is not active"})
		return
	}

	userRec, err := h.store.AuthenticateUser(r.Context(), tenant.TenantID, email)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
			return
		}
		h.logger.ErrorContext(r.Context(), "login user lookup failed",
			slog.String("tenant_id", tenant.TenantID),
			slog.String("error", err.Error()),
		)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "authentication failed"})
		return
	}

	if !userRec.IsActive {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "user account is disabled"})
		return
	}

	valid, err := middleware.VerifyPassword(req.Password, userRec.PasswordHash)
	if err != nil || !valid {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}

	if err := h.store.TouchUserLastLogin(r.Context(), tenant.TenantID, userRec.ID); err != nil {
		h.logger.WarnContext(r.Context(), "failed to update last_login_at",
			slog.String("tenant_id", tenant.TenantID),
			slog.String("user_id", userRec.ID),
			slog.String("error", err.Error()),
		)
	}

	token, err := h.jwtMgr.Sign(middleware.AuthClaims{
		UserID:   userRec.ID,
		TenantID: userRec.TenantID,
		Email:    userRec.Email,
		Role:     userRec.Role,
	})
	if err != nil {
		h.logger.ErrorContext(r.Context(), "failed to sign session jwt", slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create session"})
		return
	}

	middleware.SetSessionCookie(w, token, h.cookie)
	writeJSON(w, http.StatusOK, loginResponse{
		TenantID: userRec.TenantID,
		User: UserSummary{
			ID:       userRec.ID,
			TenantID: userRec.TenantID,
			Email:    userRec.Email,
			FullName: userRec.FullName,
			Role:     userRec.Role,
		},
	})
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxAuthBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid json payload")
	}
	return nil
}

func normalizeAndValidateEmail(raw string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" || len(trimmed) > 254 {
		return "", errors.New("valid email is required")
	}
	addr, err := mail.ParseAddress(trimmed)
	if err != nil || addr.Address != trimmed {
		return "", errors.New("valid email is required")
	}
	return trimmed, nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
