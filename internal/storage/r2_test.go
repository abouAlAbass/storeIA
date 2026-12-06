package storage

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestR2SignerGeneratePresignedPutURL_Success(t *testing.T) {
	fixedNow := time.Date(2026, 5, 10, 14, 30, 0, 0, time.UTC)
	signer, err := NewR2Signer(R2Config{
		AccountID:       "acct123",
		AccessKeyID:     "AKIAEXAMPLE",
		SecretAccessKey: "secret-key-example",
		Bucket:          "storestore-media",
		PublicBaseURL:   "https://cdn.storestore.dz/",
		Now:             func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewR2Signer failed: %v", err)
	}

	got, err := signer.GeneratePresignedPutURL(PresignPutRequest{
		TenantID:      "tenant-abc",
		ObjectKey:     "products/hero.webp",
		ContentType:   "image/webp",
		ContentLength: MaxUploadSizeBytes, // exactly 400 KiB allowed
		ExpiresIn:     30 * time.Minute,   // must clamp to MaxPresignTTL (15m)
	})
	if err != nil {
		t.Fatalf("GeneratePresignedPutURL failed: %v", err)
	}

	if got.Method != http.MethodPut {
		t.Fatalf("expected PUT method, got %q", got.Method)
	}
	if got.ObjectKey != "tenants/tenant-abc/products/hero.webp" {
		t.Fatalf("unexpected object key: %q", got.ObjectKey)
	}
	if got.PublicURL != "https://cdn.storestore.dz/tenants/tenant-abc/products/hero.webp" {
		t.Fatalf("unexpected public url: %q", got.PublicURL)
	}
	if got.RequiredHeaders["Content-Type"] != AllowedImageContentType {
		t.Fatalf("missing or wrong Content-Type header: %v", got.RequiredHeaders)
	}
	if got.RequiredHeaders["Content-Length"] != "409600" {
		t.Fatalf("missing or wrong Content-Length header: %v", got.RequiredHeaders)
	}
	if !got.ExpiresAt.Equal(fixedNow.Add(MaxPresignTTL)) {
		t.Fatalf("expected ExpiresAt clamped to %v, got %v", fixedNow.Add(MaxPresignTTL), got.ExpiresAt)
	}

	parsed, err := url.Parse(got.UploadURL)
	if err != nil {
		t.Fatalf("invalid upload url: %v", err)
	}
	if parsed.Host != "acct123.r2.cloudflarestorage.com" {
		t.Fatalf("unexpected host: %q", parsed.Host)
	}
	if parsed.Path != "/storestore-media/tenants/tenant-abc/products/hero.webp" {
		t.Fatalf("unexpected path: %q", parsed.Path)
	}

	q := parsed.Query()
	if q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" {
		t.Fatalf("unexpected algorithm: %q", q.Get("X-Amz-Algorithm"))
	}
	if q.Get("X-Amz-Credential") != "AKIAEXAMPLE/20260510/auto/s3/aws4_request" {
		t.Fatalf("unexpected credential: %q", q.Get("X-Amz-Credential"))
	}
	if q.Get("X-Amz-Date") != "20260510T143000Z" {
		t.Fatalf("unexpected date: %q", q.Get("X-Amz-Date"))
	}
	if q.Get("X-Amz-Expires") != "900" {
		t.Fatalf("expected clamped expires=900, got %q", q.Get("X-Amz-Expires"))
	}
	if q.Get("X-Amz-SignedHeaders") != "content-length;content-type;host" {
		t.Fatalf("unexpected signed headers: %q", q.Get("X-Amz-SignedHeaders"))
	}
	sig := q.Get("X-Amz-Signature")
	if len(sig) != 64 {
		t.Fatalf("expected 64-hex signature, got %q", sig)
	}
}

func TestR2SignerGeneratePresignedPutURL_ValidationErrors(t *testing.T) {
	signer, err := NewR2Signer(R2Config{
		AccountID:       "acct123",
		AccessKeyID:     "AKIAEXAMPLE",
		SecretAccessKey: "secret",
		Bucket:          "media",
	})
	if err != nil {
		t.Fatalf("NewR2Signer failed: %v", err)
	}

	tests := []struct {
		name    string
		req     PresignPutRequest
		wantErr error
	}{
		{
			name: "reject jpeg",
			req: PresignPutRequest{
				TenantID:      "t1",
				ContentType:   "image/jpeg",
				ContentLength: 1024,
			},
			wantErr: ErrInvalidContentType,
		},
		{
			name: "reject png",
			req: PresignPutRequest{
				TenantID:      "t1",
				ContentType:   "image/png",
				ContentLength: 1024,
			},
			wantErr: ErrInvalidContentType,
		},
		{
			name: "reject zero size",
			req: PresignPutRequest{
				TenantID:      "t1",
				ContentType:   "image/webp",
				ContentLength: 0,
			},
			wantErr: ErrInvalidFileSize,
		},
		{
			name: "reject over 400 KiB",
			req: PresignPutRequest{
				TenantID:      "t1",
				ContentType:   "image/webp",
				ContentLength: MaxUploadSizeBytes + 1,
			},
			wantErr: ErrFileTooLarge,
		},
		{
			name: "reject path traversal",
			req: PresignPutRequest{
				TenantID:      "t1",
				ObjectKey:     "../other/img.webp",
				ContentType:   "image/webp",
				ContentLength: 1024,
			},
			wantErr: ErrInvalidObjectKey,
		},
		{
			name: "reject non webp extension",
			req: PresignPutRequest{
				TenantID:      "t1",
				ObjectKey:     "hero.png",
				ContentType:   "image/webp",
				ContentLength: 1024,
			},
			wantErr: ErrInvalidObjectKey,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := signer.GeneratePresignedPutURL(tc.req)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected error %v, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestCloudflarePurger_PurgePageCache(t *testing.T) {
	var receivedAuth string
	var receivedFiles []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if r.URL.Path != "/zones/zone-999/purge_cache" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		receivedAuth = r.Header.Get("Authorization")
		var payload cloudflarePurgeRequest
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		receivedFiles = payload.Files
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"errors":[]}`))
	}))
	defer srv.Close()

	purger, err := NewCloudflarePurger(CloudflarePurgerConfig{
		APIToken: "cf-token-xyz",
		ZoneID:   "zone-999",
		BaseURL:  srv.URL,
		Timeout:  2 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewCloudflarePurger failed: %v", err)
	}

	err = purger.PurgePageCache(context.Background(), PageCacheTarget{
		Subdomain:    "shop1",
		BaseDomain:   "storestore.dz",
		CustomDomain: "brand.dz",
		Slug:         "promo-eid",
	})
	if err != nil {
		t.Fatalf("PurgePageCache failed: %v", err)
	}

	if receivedAuth != "Bearer cf-token-xyz" {
		t.Fatalf("unexpected auth header: %q", receivedAuth)
	}
	want := []string{
		"https://shop1.storestore.dz/promo-eid",
		"https://shop1.storestore.dz/p/promo-eid",
		"https://brand.dz/promo-eid",
		"https://brand.dz/p/promo-eid",
	}
	if len(receivedFiles) != len(want) {
		t.Fatalf("expected %d files, got %d (%v)", len(want), len(receivedFiles), receivedFiles)
	}
	for i := range want {
		if receivedFiles[i] != want[i] {
			t.Fatalf("file[%d] = %q, want %q", i, receivedFiles[i], want[i])
		}
	}
}

func TestCloudflarePurger_ChunkingAndTimeout(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	defer srv.Close()

	purger, err := NewCloudflarePurger(CloudflarePurgerConfig{
		APIToken: "tok",
		ZoneID:   "zone1",
		BaseURL:  srv.URL,
		Timeout:  2 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewCloudflarePurger failed: %v", err)
	}

	urls := make([]string, 35)
	for i := range urls {
		urls[i] = "https://shop.storestore.dz/p/item-" + string(rune('a'+(i%26))) + "-" + strings.Repeat("x", i%5+1)
	}
	// Make all 35 unique
	for i := range urls {
		urls[i] = "https://shop.storestore.dz/p/" + time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC).Format("150405")
	}

	if err := purger.PurgeURLs(context.Background(), urls); err != nil {
		t.Fatalf("PurgeURLs failed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 chunked requests for 35 URLs, got %d", calls.Load())
	}

	// Verify timeout is enforced
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	defer slowSrv.Close()

	fastTimeoutPurger, _ := NewCloudflarePurger(CloudflarePurgerConfig{
		APIToken: "tok",
		ZoneID:   "zone1",
		BaseURL:  slowSrv.URL,
		Timeout:  40 * time.Millisecond,
	})
	if err := fastTimeoutPurger.PurgeURLs(context.Background(), []string{"https://shop.storestore.dz/"}); err == nil {
		t.Fatal("expected timeout error from slow server, got nil")
	}
}

func TestR2Signer_UploadReceiptImage(t *testing.T) {
	var capturedAuth, capturedCT, capturedPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Fatalf("expected PUT, got %s", r.Method)
		}
		capturedAuth = r.Header.Get("Authorization")
		capturedCT = r.Header.Get("Content-Type")
		capturedPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	signer, err := NewR2Signer(R2Config{
		AccessKeyID:     "AKIAEXAMPLE",
		SecretAccessKey: "secret-key",
		Bucket:          "storestore-media",
		PublicBaseURL:   "https://cdn.storestore.dz",
		Endpoint:        srv.URL,
		HTTPClient:      srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewR2Signer failed: %v", err)
	}

	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	uploaded, err := signer.UploadReceiptImage(context.Background(), UploadReceiptRequest{
		TenantID: "tenant-123",
		Data:     pngBytes,
	})
	if err != nil {
		t.Fatalf("UploadReceiptImage failed: %v", err)
	}

	if !strings.HasPrefix(capturedAuth, "AWS4-HMAC-SHA256 Credential=AKIAEXAMPLE/") {
		t.Fatalf("missing SigV4 Authorization header: %q", capturedAuth)
	}
	if capturedCT != "image/png" {
		t.Fatalf("expected image/png, got %q", capturedCT)
	}
	if !strings.HasPrefix(capturedPath, "/storestore-media/tenants/tenant-123/receipts/") || !strings.HasSuffix(capturedPath, ".png") {
		t.Fatalf("unexpected upload path: %q", capturedPath)
	}
	if !strings.HasPrefix(uploaded.PublicURL, "https://cdn.storestore.dz/tenants/tenant-123/receipts/") {
		t.Fatalf("unexpected public URL: %q", uploaded.PublicURL)
	}

	// Reject non-image payload
	if _, err := signer.UploadReceiptImage(context.Background(), UploadReceiptRequest{
		TenantID: "tenant-123",
		Data:     []byte("plain text not an image"),
	}); err == nil {
		t.Fatal("expected error for non-image payload")
	}
}
