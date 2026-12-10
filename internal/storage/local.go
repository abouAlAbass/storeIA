package storage

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const (
	// LocalUploadRoutePrefix is the signed PUT endpoint prefix for local disk uploads.
	LocalUploadRoutePrefix = "/api/v1/uploads/local/"

	// LocalPublicRoutePrefix is the public GET/HEAD route prefix for serving locally stored media.
	LocalPublicRoutePrefix = "/uploads/"
)

var (
	// ErrLocalStorageNotConfigured is returned when LocalStorage is missing its base directory or signing key.
	ErrLocalStorageNotConfigured = errors.New("local storage is not configured")
)

// LocalStorageConfig configures server-side local filesystem storage (used in development and staging).
type LocalStorageConfig struct {
	BaseDir       string
	PublicBaseURL string
	SigningKey    []byte
	Now           func() time.Time
	Logger        *slog.Logger
}

// LocalStorage stores uploaded storefront images and BaridiMob receipts on the local server disk
// and exposes HMAC-signed PUT upload and public GET/HEAD serving routes.
type LocalStorage struct {
	baseDir       string
	publicBaseURL string
	signingKey    []byte
	now           func() time.Time
	logger        *slog.Logger
}

// NewLocalStorage initializes a LocalStorage backed by cfg.BaseDir, creating the directory if needed.
func NewLocalStorage(cfg LocalStorageConfig) (*LocalStorage, error) {
	baseDir := strings.TrimSpace(cfg.BaseDir)
	if baseDir == "" || len(cfg.SigningKey) == 0 {
		return nil, ErrLocalStorageNotConfigured
	}

	absDir, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, fmt.Errorf("resolve local storage dir %q: %w", baseDir, err)
	}
	if err := os.MkdirAll(absDir, 0o750); err != nil {
		return nil, fmt.Errorf("create local storage dir %q: %w", absDir, err)
	}

	// Derive an isolated HMAC key so the raw master encryption key is never used directly for URLs.
	mac := hmac.New(sha256.New, cfg.SigningKey)
	_, _ = mac.Write([]byte("storestore-local-upload-sig-v1"))
	derivedKey := mac.Sum(nil)

	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &LocalStorage{
		baseDir:       absDir,
		publicBaseURL: strings.TrimRight(strings.TrimSpace(cfg.PublicBaseURL), "/"),
		signingKey:    derivedKey,
		now:           nowFn,
		logger:        logger,
	}, nil
}

// Mount registers the signed PUT upload endpoint and public GET/HEAD media serving endpoint.
func (s *LocalStorage) Mount(r chi.Router) {
	if s == nil {
		return
	}
	r.Put(LocalUploadRoutePrefix+"*", s.HandleSignedPut)
	r.Get(LocalPublicRoutePrefix+"*", s.HandleServeMedia)
	r.Head(LocalPublicRoutePrefix+"*", s.HandleServeMedia)
}

// GeneratePresignedPutURL creates an HMAC-signed local PUT URL enforcing image/webp and <= 400 KiB.
func (s *LocalStorage) GeneratePresignedPutURL(req PresignPutRequest) (PresignedUpload, error) {
	if s == nil {
		return PresignedUpload{}, ErrLocalStorageNotConfigured
	}

	contentType := strings.ToLower(strings.TrimSpace(req.ContentType))
	if contentType != AllowedImageContentType {
		return PresignedUpload{}, fmt.Errorf("%w: got %q", ErrInvalidContentType, req.ContentType)
	}
	if req.ContentLength <= 0 {
		return PresignedUpload{}, fmt.Errorf("%w: got %d", ErrInvalidFileSize, req.ContentLength)
	}
	if req.ContentLength > MaxUploadSizeBytes {
		return PresignedUpload{}, fmt.Errorf("%w: got %d bytes", ErrFileTooLarge, req.ContentLength)
	}

	objectKey, err := buildTenantObjectKey(req.TenantID, req.ObjectKey)
	if err != nil {
		return PresignedUpload{}, err
	}

	ttl := req.ExpiresIn
	if ttl <= 0 {
		ttl = DefaultPresignTTL
	}
	if ttl > MaxPresignTTL {
		ttl = MaxPresignTTL
	}
	expiresSec := int64(ttl / time.Second)
	if expiresSec < 1 {
		expiresSec = 1
	}

	now := s.now().UTC()
	expiresAt := now.Add(time.Duration(expiresSec) * time.Second)
	expiresUnix := expiresAt.Unix()
	contentLengthStr := strconv.FormatInt(req.ContentLength, 10)
	sig := s.signUpload(objectKey, AllowedImageContentType, req.ContentLength, expiresUnix)

	uploadPath := fmt.Sprintf("%s%s?expires=%d&size=%d&sig=%s",
		LocalUploadRoutePrefix,
		objectKey,
		expiresUnix,
		req.ContentLength,
		sig,
	)
	uploadURL := uploadPath
	publicURL := LocalPublicRoutePrefix + objectKey
	if s.publicBaseURL != "" {
		uploadURL = s.publicBaseURL + uploadPath
		publicURL = s.publicBaseURL + publicURL
	}

	return PresignedUpload{
		UploadURL: uploadURL,
		PublicURL: publicURL,
		ObjectKey: objectKey,
		Method:    http.MethodPut,
		RequiredHeaders: map[string]string{
			"Content-Type":   AllowedImageContentType,
			"Content-Length": contentLengthStr,
		},
		ExpiresAt: expiresAt,
	}, nil
}

// UploadReceiptImage validates an image payload (JPEG, PNG, or WebP up to 2 MiB)
// and saves it atomically to local disk under tenants/<tenantID>/receipts/.
func (s *LocalStorage) UploadReceiptImage(ctx context.Context, req UploadReceiptRequest) (UploadedReceipt, error) {
	if s == nil {
		return UploadedReceipt{}, ErrLocalStorageNotConfigured
	}
	if err := ctx.Err(); err != nil {
		return UploadedReceipt{}, fmt.Errorf("upload receipt cancelled: %w", err)
	}

	tid := strings.TrimSpace(req.TenantID)
	if tid == "" || strings.ContainsAny(tid, "/\\ \t\r\n") || strings.Contains(tid, "..") {
		return UploadedReceipt{}, fmt.Errorf("%w: invalid tenant_id", ErrInvalidObjectKey)
	}

	size := int64(len(req.Data))
	if size <= 0 {
		return UploadedReceipt{}, fmt.Errorf("%w: empty receipt image", ErrInvalidFileSize)
	}
	if size > MaxReceiptUploadSizeBytes {
		return UploadedReceipt{}, fmt.Errorf("receipt image exceeds maximum allowed 2 MiB: got %d bytes", size)
	}

	contentType := http.DetectContentType(req.Data)
	ext := ""
	switch contentType {
	case "image/jpeg":
		ext = ".jpg"
	case "image/png":
		ext = ".png"
	case "image/webp":
		ext = ".webp"
	default:
		return UploadedReceipt{}, fmt.Errorf("unsupported receipt image content type %q (allowed: image/jpeg, image/png, image/webp)", contentType)
	}

	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return UploadedReceipt{}, fmt.Errorf("generate receipt object key: %w", err)
	}
	objectKey := fmt.Sprintf("tenants/%s/receipts/%s%s", tid, hex.EncodeToString(rnd[:]), ext)

	destPath, err := s.resolveSafePath(objectKey)
	if err != nil {
		return UploadedReceipt{}, err
	}
	if err := writeFileAtomic(destPath, req.Data); err != nil {
		return UploadedReceipt{}, fmt.Errorf("write local receipt image: %w", err)
	}

	publicURL := LocalPublicRoutePrefix + objectKey
	if s.publicBaseURL != "" {
		publicURL = s.publicBaseURL + publicURL
	}

	return UploadedReceipt{
		ObjectKey:   objectKey,
		PublicURL:   publicURL,
		ContentType: contentType,
		SizeBytes:   size,
	}, nil
}

// HandleSignedPut accepts a presigned PUT upload for a WebP image and writes it atomically to disk.
func (s *LocalStorage) HandleSignedPut(w http.ResponseWriter, r *http.Request) {
	objectKey := strings.TrimPrefix(r.URL.Path, LocalUploadRoutePrefix)
	cleanKey, err := sanitizeObjectKey(objectKey)
	if err != nil || !strings.HasSuffix(strings.ToLower(cleanKey), ".webp") {
		http.Error(w, "invalid object key", http.StatusBadRequest)
		return
	}

	q := r.URL.Query()
	expiresUnix, err := strconv.ParseInt(q.Get("expires"), 10, 64)
	if err != nil || expiresUnix <= 0 {
		http.Error(w, "invalid expires parameter", http.StatusBadRequest)
		return
	}
	if s.now().UTC().Unix() > expiresUnix {
		http.Error(w, "upload url expired", http.StatusForbidden)
		return
	}

	expectedSize, err := strconv.ParseInt(q.Get("size"), 10, 64)
	if err != nil || expectedSize <= 0 || expectedSize > MaxUploadSizeBytes {
		http.Error(w, "invalid size parameter", http.StatusBadRequest)
		return
	}

	providedSig := strings.TrimSpace(q.Get("sig"))
	expectedSig := s.signUpload(cleanKey, AllowedImageContentType, expectedSize, expiresUnix)
	if !hmac.Equal([]byte(providedSig), []byte(expectedSig)) {
		http.Error(w, "invalid upload signature", http.StatusForbidden)
		return
	}

	contentType := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]))
	if contentType != AllowedImageContentType {
		http.Error(w, "only image/webp content type is allowed", http.StatusUnsupportedMediaType)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, MaxUploadSizeBytes)
	data, err := io.ReadAll(io.LimitReader(r.Body, MaxUploadSizeBytes+1))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "file size exceeds maximum allowed 400 KiB", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "failed to read upload body", http.StatusBadRequest)
		return
	}
	if int64(len(data)) != expectedSize {
		http.Error(w, "content length mismatch", http.StatusBadRequest)
		return
	}

	detectedType := http.DetectContentType(data)
	if detectedType != AllowedImageContentType {
		http.Error(w, "uploaded payload is not a valid image/webp file", http.StatusUnsupportedMediaType)
		return
	}

	destPath, err := s.resolveSafePath(cleanKey)
	if err != nil {
		http.Error(w, "invalid destination path", http.StatusBadRequest)
		return
	}
	if err := writeFileAtomic(destPath, data); err != nil {
		s.logger.ErrorContext(r.Context(), "write local upload failed",
			slog.String("object_key", cleanKey),
			slog.String("error", err.Error()),
		)
		http.Error(w, "failed to store uploaded file", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

// HandleServeMedia serves previously uploaded images from local disk with strict path and extension checks.
func (s *LocalStorage) HandleServeMedia(w http.ResponseWriter, r *http.Request) {
	objectKey := strings.TrimPrefix(r.URL.Path, LocalPublicRoutePrefix)
	cleanKey, err := sanitizeObjectKey(objectKey)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	contentType, ok := allowedMediaContentType(cleanKey)
	if !ok {
		http.NotFound(w, r)
		return
	}

	fullPath, err := s.resolveSafePath(cleanKey)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	f, err := os.Open(fullPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

func (s *LocalStorage) signUpload(objectKey, contentType string, size, expiresUnix int64) string {
	payload := fmt.Sprintf("PUT\n%s\n%s\n%d\n%d", objectKey, contentType, size, expiresUnix)
	return hex.EncodeToString(hmacSHA256(s.signingKey, []byte(payload)))
}

func (s *LocalStorage) resolveSafePath(cleanKey string) (string, error) {
	if cleanKey == "" {
		return "", ErrInvalidObjectKey
	}
	target := filepath.Join(s.baseDir, filepath.FromSlash(cleanKey))
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidObjectKey, err)
	}
	rel, err := filepath.Rel(s.baseDir, absTarget)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("%w: path escapes storage root", ErrInvalidObjectKey)
	}
	return absTarget, nil
}

func sanitizeObjectKey(raw string) (string, error) {
	trimmed := strings.TrimLeft(strings.TrimSpace(raw), "/")
	if trimmed == "" || strings.ContainsAny(trimmed, "\\\x00") || strings.Contains(trimmed, "..") {
		return "", ErrInvalidObjectKey
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == "/" || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", ErrInvalidObjectKey
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") {
			return "", ErrInvalidObjectKey
		}
	}
	return cleaned, nil
}

func allowedMediaContentType(objectKey string) (string, bool) {
	switch strings.ToLower(path.Ext(objectKey)) {
	case ".webp":
		return "image/webp", true
	case ".jpg", ".jpeg":
		return "image/jpeg", true
	case ".png":
		return "image/png", true
	default:
		return "", false
	}
}

func writeFileAtomic(destPath string, data []byte) error {
	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create parent directory: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Chmod(0o640); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpName, destPath); err != nil {
		return fmt.Errorf("rename temp file into place: %w", err)
	}
	cleanup = false
	return nil
}
