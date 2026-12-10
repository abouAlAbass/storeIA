package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

// minimalValidWebP is a valid 16-byte RIFF/WEBP header recognized by http.DetectContentType as image/webp.
var minimalValidWebP = []byte{
	'R', 'I', 'F', 'F', 0x08, 0x00, 0x00, 0x00,
	'W', 'E', 'B', 'P', 'V', 'P', '8', ' ',
}

// minimalValidPNG is a valid PNG signature recognized by http.DetectContentType as image/png.
var minimalValidPNG = []byte{
	0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
	0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
}

func TestLocalStorage_PresignPutAndServe(t *testing.T) {
	fixedNow := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()

	ls, err := NewLocalStorage(LocalStorageConfig{
		BaseDir:       dir,
		PublicBaseURL: "https://staging.storestore.dz",
		SigningKey:    []byte("0123456789abcdef0123456789abcdef"),
		Now:           func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewLocalStorage: %v", err)
	}

	r := chi.NewRouter()
	ls.Mount(r)

	presigned, err := ls.GeneratePresignedPutURL(PresignPutRequest{
		TenantID:      "tenant-1",
		ObjectKey:     "products/hero.webp",
		ContentType:   "image/webp",
		ContentLength: int64(len(minimalValidWebP)),
		ExpiresIn:     30 * time.Minute, // must clamp to MaxPresignTTL (15m)
	})
	if err != nil {
		t.Fatalf("GeneratePresignedPutURL: %v", err)
	}

	if presigned.Method != http.MethodPut {
		t.Fatalf("expected PUT, got %q", presigned.Method)
	}
	if presigned.ObjectKey != "tenants/tenant-1/products/hero.webp" {
		t.Fatalf("unexpected object key: %q", presigned.ObjectKey)
	}
	if presigned.PublicURL != "https://staging.storestore.dz/uploads/tenants/tenant-1/products/hero.webp" {
		t.Fatalf("unexpected public url: %q", presigned.PublicURL)
	}
	if !presigned.ExpiresAt.Equal(fixedNow.Add(MaxPresignTTL)) {
		t.Fatalf("expected ExpiresAt clamped to %v, got %v", fixedNow.Add(MaxPresignTTL), presigned.ExpiresAt)
	}

	// Execute PUT against the router using the path+query from UploadURL.
	putTarget := strings.TrimPrefix(presigned.UploadURL, "https://staging.storestore.dz")
	putReq := httptest.NewRequest(http.MethodPut, putTarget, bytes.NewReader(minimalValidWebP))
	putReq.Header.Set("Content-Type", "image/webp")
	putRes := httptest.NewRecorder()
	r.ServeHTTP(putRes, putReq)
	if putRes.Code != http.StatusOK {
		t.Fatalf("expected 200 on signed PUT, got %d: %s", putRes.Code, putRes.Body.String())
	}

	// Verify file exists on disk.
	diskPath := filepath.Join(dir, "tenants", "tenant-1", "products", "hero.webp")
	saved, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("expected uploaded file at %s: %v", diskPath, err)
	}
	if !bytes.Equal(saved, minimalValidWebP) {
		t.Fatalf("file content mismatch on disk")
	}

	// Verify public GET serves the uploaded file with proper headers.
	getTarget := strings.TrimPrefix(presigned.PublicURL, "https://staging.storestore.dz")
	getReq := httptest.NewRequest(http.MethodGet, getTarget, nil)
	getRes := httptest.NewRecorder()
	r.ServeHTTP(getRes, getReq)
	if getRes.Code != http.StatusOK {
		t.Fatalf("expected 200 on GET, got %d", getRes.Code)
	}
	if ct := getRes.Header().Get("Content-Type"); ct != "image/webp" {
		t.Fatalf("expected Content-Type image/webp, got %q", ct)
	}
	if nosniff := getRes.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options nosniff, got %q", nosniff)
	}
	body, _ := io.ReadAll(getRes.Body)
	if !bytes.Equal(body, minimalValidWebP) {
		t.Fatalf("served body does not match uploaded bytes")
	}
}

func TestLocalStorage_SignedPutSecurityChecks(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	ls, err := NewLocalStorage(LocalStorageConfig{
		BaseDir:    t.TempDir(),
		SigningKey: []byte("0123456789abcdef0123456789abcdef"),
		Now:        func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewLocalStorage: %v", err)
	}

	r := chi.NewRouter()
	ls.Mount(r)

	presigned, err := ls.GeneratePresignedPutURL(PresignPutRequest{
		TenantID:      "t1",
		ObjectKey:     "item.webp",
		ContentType:   "image/webp",
		ContentLength: int64(len(minimalValidWebP)),
		ExpiresIn:     2 * time.Minute,
	})
	if err != nil {
		t.Fatalf("GeneratePresignedPutURL: %v", err)
	}

	t.Run("reject tampered signature", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPut, presigned.UploadURL+"deadbeef", bytes.NewReader(minimalValidWebP))
		req.Header.Set("Content-Type", "image/webp")
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		if res.Code != http.StatusForbidden {
			t.Fatalf("expected 403, got %d", res.Code)
		}
	})

	t.Run("reject non-webp payload disguised as webp", func(t *testing.T) {
		fake := []byte("<html>not webp!!") // exact 16 bytes
		req := httptest.NewRequest(http.MethodPut, presigned.UploadURL, bytes.NewReader(fake))
		req.Header.Set("Content-Type", "image/webp")
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		if res.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("expected 415, got %d: %s", res.Code, res.Body.String())
		}
	})

	t.Run("reject size mismatch", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPut, presigned.UploadURL, bytes.NewReader(minimalValidWebP[:8]))
		req.Header.Set("Content-Type", "image/webp")
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		if res.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", res.Code)
		}
	})

	t.Run("reject expired url", func(t *testing.T) {
		now = now.Add(3 * time.Minute)
		req := httptest.NewRequest(http.MethodPut, presigned.UploadURL, bytes.NewReader(minimalValidWebP))
		req.Header.Set("Content-Type", "image/webp")
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		if res.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for expired URL, got %d", res.Code)
		}
	})

	t.Run("reject path traversal on GET", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/uploads/tenants/../secret.webp", nil)
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		if res.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", res.Code)
		}
	})
}

func TestLocalStorage_UploadReceiptImage(t *testing.T) {
	dir := t.TempDir()
	ls, err := NewLocalStorage(LocalStorageConfig{
		BaseDir:       dir,
		PublicBaseURL: "https://staging.storestore.dz",
		SigningKey:    []byte("0123456789abcdef0123456789abcdef"),
	})
	if err != nil {
		t.Fatalf("NewLocalStorage: %v", err)
	}

	uploaded, err := ls.UploadReceiptImage(context.Background(), UploadReceiptRequest{
		TenantID: "tenant-99",
		Data:     minimalValidPNG,
	})
	if err != nil {
		t.Fatalf("UploadReceiptImage: %v", err)
	}
	if uploaded.ContentType != "image/png" {
		t.Fatalf("expected image/png, got %q", uploaded.ContentType)
	}
	if !strings.HasPrefix(uploaded.ObjectKey, "tenants/tenant-99/receipts/") || !strings.HasSuffix(uploaded.ObjectKey, ".png") {
		t.Fatalf("unexpected object key: %q", uploaded.ObjectKey)
	}
	if uploaded.PublicURL != "https://staging.storestore.dz/uploads/"+uploaded.ObjectKey {
		t.Fatalf("unexpected public url: %q", uploaded.PublicURL)
	}

	// Verify GET serves the uploaded receipt.
	r := chi.NewRouter()
	ls.Mount(r)
	getReq := httptest.NewRequest(http.MethodGet, "/uploads/"+uploaded.ObjectKey, nil)
	getRes := httptest.NewRecorder()
	r.ServeHTTP(getRes, getReq)
	if getRes.Code != http.StatusOK {
		t.Fatalf("expected 200 serving receipt, got %d", getRes.Code)
	}
	if ct := getRes.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("expected image/png, got %q", ct)
	}
}

func TestLocalStorage_ValidationErrors(t *testing.T) {
	ls, err := NewLocalStorage(LocalStorageConfig{
		BaseDir:    t.TempDir(),
		SigningKey: []byte("0123456789abcdef0123456789abcdef"),
	})
	if err != nil {
		t.Fatalf("NewLocalStorage: %v", err)
	}

	if _, err := ls.GeneratePresignedPutURL(PresignPutRequest{
		TenantID:      "t1",
		ContentType:   "image/png",
		ContentLength: 1024,
	}); !errors.Is(err, ErrInvalidContentType) {
		t.Fatalf("expected ErrInvalidContentType, got %v", err)
	}

	if _, err := ls.GeneratePresignedPutURL(PresignPutRequest{
		TenantID:      "t1",
		ContentType:   "image/webp",
		ContentLength: MaxUploadSizeBytes + 1,
	}); !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("expected ErrFileTooLarge, got %v", err)
	}
}
