package storage

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxUploadSizeBytes enforces the strict 400 KiB limit for storefront media uploads.
	MaxUploadSizeBytes int64 = 400 * 1024

	// MaxReceiptUploadSizeBytes caps BaridiMob/CCP payment receipt screenshots at 2 MiB.
	MaxReceiptUploadSizeBytes int64 = 2 * 1024 * 1024

	// DefaultR2UploadTimeout bounds direct server-side PUT uploads to Cloudflare R2.
	DefaultR2UploadTimeout = 15 * time.Second

	// AllowedImageContentType restricts presigned uploads strictly to WebP images.
	AllowedImageContentType = "image/webp"

	// DefaultPresignTTL is the default validity window for a presigned PUT URL.
	DefaultPresignTTL = 5 * time.Minute

	// MaxPresignTTL caps presigned PUT URL validity to limit exposure if leaked.
	MaxPresignTTL = 15 * time.Minute

	// DefaultCloudflareTimeout bounds outbound Cloudflare Edge cache purge requests.
	DefaultCloudflareTimeout = 10 * time.Second

	// DefaultCloudflareAPIBaseURL is the Cloudflare v4 API endpoint.
	DefaultCloudflareAPIBaseURL = "https://api.cloudflare.com/client/v4"

	r2SigningRegion           = "auto"
	r2SigningService          = "s3"
	r2UnsignedPayload         = "UNSIGNED-PAYLOAD"
	cloudflareMaxPurgeURLs    = 30
	maxCloudflareResponseSize = 16 << 10 // 16 KiB
)

var (
	// ErrInvalidContentType is returned when a presign request specifies a content type other than image/webp.
	ErrInvalidContentType = errors.New("only image/webp content type is allowed")

	// ErrFileTooLarge is returned when the requested upload exceeds MaxUploadSizeBytes (400 KiB).
	ErrFileTooLarge = errors.New("file size exceeds maximum allowed 400 KiB")

	// ErrInvalidFileSize is returned when the requested upload size is <= 0.
	ErrInvalidFileSize = errors.New("file size must be positive")

	// ErrInvalidObjectKey is returned when the requested tenant or object key is invalid.
	ErrInvalidObjectKey = errors.New("invalid object key")

	// ErrR2NotConfigured is returned when required R2 credentials or bucket settings are missing.
	ErrR2NotConfigured = errors.New("cloudflare r2 storage is not configured")

	// ErrCloudflareNotConfigured is returned when Cloudflare API token or Zone ID is missing.
	ErrCloudflareNotConfigured = errors.New("cloudflare cache purge is not configured")
)

// R2Config configures Cloudflare R2 S3-compatible presigned URL generation.
type R2Config struct {
	AccountID       string
	AccessKeyID     string
	SecretAccessKey string
	Bucket          string
	PublicBaseURL   string
	// Endpoint optionally overrides https://<AccountID>.r2.cloudflarestorage.com (useful for tests).
	Endpoint      string
	HTTPClient    *http.Client
	UploadTimeout time.Duration
	Now           func() time.Time
}

// UploadReceiptRequest defines a server-side BaridiMob/CCP receipt image upload to R2.
type UploadReceiptRequest struct {
	TenantID string
	Data     []byte
}

// UploadedReceipt describes a receipt image stored in Cloudflare R2.
type UploadedReceipt struct {
	ObjectKey   string `json:"object_key"`
	PublicURL   string `json:"public_url"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
}

// PresignPutRequest defines the validated parameters for generating a presigned R2 PUT URL.
type PresignPutRequest struct {
	TenantID      string
	ObjectKey     string // Optional relative key; if empty, a random tenant-scoped .webp key is generated.
	ContentType   string
	ContentLength int64
	ExpiresIn     time.Duration
}

// PresignedUpload contains the signed PUT URL, public CDN URL, and mandatory upload headers.
type PresignedUpload struct {
	UploadURL       string            `json:"upload_url"`
	PublicURL       string            `json:"public_url"`
	ObjectKey       string            `json:"object_key"`
	Method          string            `json:"method"`
	RequiredHeaders map[string]string `json:"required_headers"`
	ExpiresAt       time.Time         `json:"expires_at"`
}

// R2Signer generates AWS Signature Version 4 presigned PUT URLs for Cloudflare R2
// using only the Go standard library (zero heavy AWS SDK dependencies).
type R2Signer struct {
	accountID       string
	accessKeyID     string
	secretAccessKey string
	bucket          string
	publicBaseURL   string
	endpointHost    string
	endpointScheme  string
	httpClient      *http.Client
	uploadTimeout   time.Duration
	now             func() time.Time
}

// NewR2Signer constructs an R2Signer from configuration.
func NewR2Signer(cfg R2Config) (*R2Signer, error) {
	accountID := strings.TrimSpace(cfg.AccountID)
	accessKeyID := strings.TrimSpace(cfg.AccessKeyID)
	secretAccessKey := strings.TrimSpace(cfg.SecretAccessKey)
	bucket := strings.TrimSpace(cfg.Bucket)
	publicBaseURL := strings.TrimRight(strings.TrimSpace(cfg.PublicBaseURL), "/")

	if accessKeyID == "" || secretAccessKey == "" || bucket == "" || (accountID == "" && strings.TrimSpace(cfg.Endpoint) == "") {
		return nil, ErrR2NotConfigured
	}

	endpointScheme := "https"
	endpointHost := accountID + ".r2.cloudflarestorage.com"
	if ep := strings.TrimSpace(cfg.Endpoint); ep != "" {
		u, err := url.Parse(ep)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, fmt.Errorf("invalid r2 endpoint %q", ep)
		}
		endpointScheme = u.Scheme
		endpointHost = u.Host
	}

	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	uploadTimeout := cfg.UploadTimeout
	if uploadTimeout <= 0 {
		uploadTimeout = DefaultR2UploadTimeout
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: uploadTimeout,
			Transport: &http.Transport{
				MaxIdleConns:        8,
				MaxIdleConnsPerHost: 4,
				IdleConnTimeout:     60 * time.Second,
			},
		}
	}

	return &R2Signer{
		accountID:       accountID,
		accessKeyID:     accessKeyID,
		secretAccessKey: secretAccessKey,
		bucket:          bucket,
		publicBaseURL:   publicBaseURL,
		endpointHost:    endpointHost,
		endpointScheme:  endpointScheme,
		httpClient:      httpClient,
		uploadTimeout:   uploadTimeout,
		now:             nowFn,
	}, nil
}

// GeneratePresignedPutURL creates a SigV4 presigned PUT URL for Cloudflare R2 that strictly
// enforces Content-Type: image/webp and Content-Length <= 400 KiB via signed headers.
func (s *R2Signer) GeneratePresignedPutURL(req PresignPutRequest) (PresignedUpload, error) {
	if s == nil {
		return PresignedUpload{}, ErrR2NotConfigured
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
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	credentialScope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, r2SigningRegion, r2SigningService)
	credential := fmt.Sprintf("%s/%s", s.accessKeyID, credentialScope)

	// Sign content-length, content-type, and host so R2 rejects mismatched MIME types or sizes.
	const signedHeaders = "content-length;content-type;host"
	contentLengthStr := strconv.FormatInt(req.ContentLength, 10)

	canonicalURI := encodeS3Path("/" + s.bucket + "/" + objectKey)

	queryParams := map[string]string{
		"X-Amz-Algorithm":     "AWS4-HMAC-SHA256",
		"X-Amz-Credential":    credential,
		"X-Amz-Date":          amzDate,
		"X-Amz-Expires":       strconv.FormatInt(expiresSec, 10),
		"X-Amz-SignedHeaders": signedHeaders,
	}
	canonicalQuery := encodeCanonicalQuery(queryParams)

	canonicalHeaders := fmt.Sprintf(
		"content-length:%s\ncontent-type:%s\nhost:%s\n",
		contentLengthStr,
		AllowedImageContentType,
		strings.ToLower(s.endpointHost),
	)

	canonicalRequest := strings.Join([]string{
		http.MethodPut,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		signedHeaders,
		r2UnsignedPayload,
	}, "\n")

	hashedCanonicalRequest := sha256Hex([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credentialScope,
		hashedCanonicalRequest,
	}, "\n")

	signingKey := deriveAWS4SigningKey(s.secretAccessKey, dateStamp, r2SigningRegion, r2SigningService)
	signature := hex.EncodeToString(hmacSHA256(signingKey, []byte(stringToSign)))

	uploadURL := fmt.Sprintf(
		"%s://%s%s?%s&X-Amz-Signature=%s",
		s.endpointScheme,
		s.endpointHost,
		canonicalURI,
		canonicalQuery,
		signature,
	)

	publicURL := ""
	if s.publicBaseURL != "" {
		publicURL = s.publicBaseURL + "/" + objectKey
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
		ExpiresAt: now.Add(time.Duration(expiresSec) * time.Second),
	}, nil
}

// UploadReceiptImage validates an image payload (JPEG, PNG, or WebP up to 2 MiB)
// and uploads it directly to Cloudflare R2 under tenants/<tenantID>/receipts/
// using AWS Signature Version 4.
func (s *R2Signer) UploadReceiptImage(ctx context.Context, req UploadReceiptRequest) (UploadedReceipt, error) {
	if s == nil {
		return UploadedReceipt{}, ErrR2NotConfigured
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

	now := s.now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	credentialScope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, r2SigningRegion, r2SigningService)

	payloadHash := sha256Hex(req.Data)
	canonicalURI := encodeS3Path("/" + s.bucket + "/" + objectKey)

	const signedHeaders = "content-type;host;x-amz-content-sha256;x-amz-date"
	canonicalHeaders := fmt.Sprintf(
		"content-type:%s\nhost:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n",
		contentType,
		strings.ToLower(s.endpointHost),
		payloadHash,
		amzDate,
	)

	canonicalRequest := strings.Join([]string{
		http.MethodPut,
		canonicalURI,
		"",
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credentialScope,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")

	signingKey := deriveAWS4SigningKey(s.secretAccessKey, dateStamp, r2SigningRegion, r2SigningService)
	signature := hex.EncodeToString(hmacSHA256(signingKey, []byte(stringToSign)))

	authHeader := fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		s.accessKeyID,
		credentialScope,
		signedHeaders,
		signature,
	)

	uploadURL := fmt.Sprintf("%s://%s%s", s.endpointScheme, s.endpointHost, canonicalURI)

	reqCtx, cancel := context.WithTimeout(ctx, s.uploadTimeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPut, uploadURL, bytes.NewReader(req.Data))
	if err != nil {
		return UploadedReceipt{}, fmt.Errorf("create r2 put request: %w", err)
	}
	httpReq.ContentLength = size
	httpReq.Header.Set("Content-Type", contentType)
	httpReq.Header.Set("X-Amz-Content-Sha256", payloadHash)
	httpReq.Header.Set("X-Amz-Date", amzDate)
	httpReq.Header.Set("Authorization", authHeader)

	resp, err := s.httpClient.Do(httpReq)
	if err != nil {
		return UploadedReceipt{}, fmt.Errorf("upload receipt to r2: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return UploadedReceipt{}, fmt.Errorf("r2 upload returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	publicURL := uploadURL
	if s.publicBaseURL != "" {
		publicURL = s.publicBaseURL + "/" + objectKey
	}

	return UploadedReceipt{
		ObjectKey:   objectKey,
		PublicURL:   publicURL,
		ContentType: contentType,
		SizeBytes:   size,
	}, nil
}

func buildTenantObjectKey(tenantID, rawKey string) (string, error) {
	tid := strings.TrimSpace(tenantID)
	if tid == "" || strings.ContainsAny(tid, "/\\ \t\r\n") || strings.Contains(tid, "..") {
		return "", fmt.Errorf("%w: invalid tenant_id", ErrInvalidObjectKey)
	}

	cleaned := strings.TrimLeft(strings.TrimSpace(rawKey), "/")
	if cleaned == "" {
		var rnd [16]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return "", fmt.Errorf("generate random object key: %w", err)
		}
		return fmt.Sprintf("tenants/%s/%s.webp", tid, hex.EncodeToString(rnd[:])), nil
	}

	if strings.Contains(cleaned, "\\") || strings.Contains(cleaned, "..") {
		return "", fmt.Errorf("%w: path traversal not allowed", ErrInvalidObjectKey)
	}
	cleaned = path.Clean(cleaned)
	if cleaned == "." || cleaned == "/" || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("%w: invalid path", ErrInvalidObjectKey)
	}
	if !strings.HasSuffix(strings.ToLower(cleaned), ".webp") {
		return "", fmt.Errorf("%w: object key must end with .webp", ErrInvalidObjectKey)
	}

	prefix := "tenants/" + tid + "/"
	if strings.HasPrefix(cleaned, prefix) {
		return cleaned, nil
	}
	return prefix + cleaned, nil
}

func deriveAWS4SigningKey(secretKey, dateStamp, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secretKey), []byte(dateStamp))
	kRegion := hmacSHA256(kDate, []byte(region))
	kService := hmacSHA256(kRegion, []byte(service))
	return hmacSHA256(kService, []byte("aws4_request"))
}

func hmacSHA256(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(data)
	return mac.Sum(nil)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// awsPercentEncode follows RFC 3986 unreserved characters required by AWS SigV4.
func awsPercentEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else if c == '/' && !encodeSlash {
			b.WriteByte('/')
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func encodeS3Path(p string) string {
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return awsPercentEncode(p, false)
}

func encodeCanonicalQuery(params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(awsPercentEncode(k, true))
		b.WriteByte('=')
		b.WriteString(awsPercentEncode(params[k], true))
	}
	return b.String()
}

// CloudflarePurgerConfig configures targeted Cloudflare Edge cache purging.
type CloudflarePurgerConfig struct {
	APIToken   string
	ZoneID     string
	BaseURL    string
	HTTPClient *http.Client
	Timeout    time.Duration
}

// PageCacheTarget identifies the domains and page slug whose Cloudflare Edge cache
// entries must be invalidated when a seller updates or publishes a page.
type PageCacheTarget struct {
	Subdomain    string // e.g. "shop1"
	BaseDomain   string // e.g. "storestore.dz"
	CustomDomain string // optional active custom domain, e.g. "mybrand.dz"
	Slug         string // e.g. "home" or "promo-ramadan"
	Scheme       string // defaults to "https"
}

// CloudflarePurger performs targeted URL cache purges via the Cloudflare v4 API.
type CloudflarePurger struct {
	apiToken   string
	zoneID     string
	baseURL    string
	httpClient *http.Client
	timeout    time.Duration
}

// NewCloudflarePurger constructs a CloudflarePurger with explicit timeouts and bounded transport.
func NewCloudflarePurger(cfg CloudflarePurgerConfig) (*CloudflarePurger, error) {
	apiToken := strings.TrimSpace(cfg.APIToken)
	zoneID := strings.TrimSpace(cfg.ZoneID)
	if apiToken == "" || zoneID == "" {
		return nil, ErrCloudflareNotConfigured
	}

	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultCloudflareAPIBaseURL
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultCloudflareTimeout
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				MaxIdleConns:        8,
				MaxIdleConnsPerHost: 4,
				IdleConnTimeout:     60 * time.Second,
			},
		}
	}

	return &CloudflarePurger{
		apiToken:   apiToken,
		zoneID:     zoneID,
		baseURL:    baseURL,
		httpClient: httpClient,
		timeout:    timeout,
	}, nil
}

type cloudflarePurgeRequest struct {
	Files []string `json:"files"`
}

type cloudflarePurgeResponse struct {
	Success bool `json:"success"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
}

// PurgePageCache builds the targeted public URLs for an updated storefront page
// (both subdomain and active custom domain if set) and purges them from Cloudflare Edge.
func (p *CloudflarePurger) PurgePageCache(ctx context.Context, target PageCacheTarget) error {
	urls := BuildPageCacheURLs(target)
	if len(urls) == 0 {
		return errors.New("purge page cache: no target URLs could be constructed")
	}
	return p.PurgeURLs(ctx, urls)
}

// BuildPageCacheURLs computes the deduplicated list of Cloudflare Edge URLs for a page.
func BuildPageCacheURLs(target PageCacheTarget) []string {
	scheme := strings.ToLower(strings.TrimSpace(target.Scheme))
	if scheme != "http" && scheme != "https" {
		scheme = "https"
	}

	hosts := make([]string, 0, 2)
	sub := strings.Trim(strings.ToLower(strings.TrimSpace(target.Subdomain)), ".")
	base := strings.Trim(strings.ToLower(strings.TrimSpace(target.BaseDomain)), ".")
	if sub != "" && base != "" {
		hosts = append(hosts, sub+"."+base)
	}
	if custom := strings.Trim(strings.ToLower(strings.TrimSpace(target.CustomDomain)), "."); custom != "" {
		if len(hosts) == 0 || hosts[0] != custom {
			hosts = append(hosts, custom)
		}
	}
	if len(hosts) == 0 {
		return nil
	}

	slug := strings.Trim(strings.TrimSpace(target.Slug), "/")
	paths := make([]string, 0, 2)
	if slug == "" || strings.EqualFold(slug, "home") {
		paths = append(paths, "/")
	} else {
		paths = append(paths, "/"+slug, "/p/"+slug)
	}

	seen := make(map[string]struct{}, len(hosts)*len(paths))
	urls := make([]string, 0, len(hosts)*len(paths))
	for _, host := range hosts {
		for _, p := range paths {
			full := scheme + "://" + host + p
			if _, exists := seen[full]; !exists {
				seen[full] = struct{}{}
				urls = append(urls, full)
			}
		}
	}
	return urls
}

// PurgeURLs purges the specified URLs from Cloudflare Edge cache in chunks of 30
// (Cloudflare API limit per request) with an explicit context timeout.
func (p *CloudflarePurger) PurgeURLs(ctx context.Context, rawURLs []string) error {
	if p == nil {
		return ErrCloudflareNotConfigured
	}

	seen := make(map[string]struct{}, len(rawURLs))
	cleanURLs := make([]string, 0, len(rawURLs))
	for _, raw := range rawURLs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		u, err := url.Parse(trimmed)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("invalid purge url %q", raw)
		}
		if _, exists := seen[trimmed]; !exists {
			seen[trimmed] = struct{}{}
			cleanURLs = append(cleanURLs, trimmed)
		}
	}

	if len(cleanURLs) == 0 {
		return nil
	}

	for start := 0; start < len(cleanURLs); start += cloudflareMaxPurgeURLs {
		end := start + cloudflareMaxPurgeURLs
		if end > len(cleanURLs) {
			end = len(cleanURLs)
		}
		if err := p.purgeChunk(ctx, cleanURLs[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func (p *CloudflarePurger) purgeChunk(ctx context.Context, urls []string) error {
	bodyBytes, err := json.Marshal(cloudflarePurgeRequest{Files: urls})
	if err != nil {
		return fmt.Errorf("marshal cloudflare purge request: %w", err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	endpoint := fmt.Sprintf("%s/zones/%s/purge_cache", p.baseURL, url.PathEscape(p.zoneID))
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return fmt.Errorf("create cloudflare purge request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+p.apiToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("cloudflare purge request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, maxCloudflareResponseSize))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("cloudflare purge returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var parsed cloudflarePurgeResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return fmt.Errorf("decode cloudflare purge response: %w", err)
	}
	if !parsed.Success {
		if len(parsed.Errors) > 0 {
			return fmt.Errorf("cloudflare purge failed (%d): %s", parsed.Errors[0].Code, parsed.Errors[0].Message)
		}
		return errors.New("cloudflare purge failed with success=false")
	}

	return nil
}
