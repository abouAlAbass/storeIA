package integrations

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"storestore/internal/middleware"
	"storestore/internal/tracking"
	"storestore/internal/worker"
)

func TestGSheetsClientAppendOrderRow_SuccessAndSanitization(t *testing.T) {
	var gotAuth string
	var gotPath string
	var gotQuery string
	var gotBody gsheetsValueRange

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"updates":{"updatedRows":1}}`))
	}))
	defer srv.Close()

	client := NewGSheetsClient(GSheetsClientConfig{
		BaseURL: srv.URL,
		Timeout: 2 * time.Second,
	})

	err := client.AppendOrderRow(context.Background(), GSheetsStoreConfig{
		SpreadsheetID: "sheet-123",
		SheetName:     "Orders",
		AccessToken:   "oauth-token-abc",
	}, ExportOrder{
		ID:            "ord-1",
		OrderNumber:   "ORD-001",
		Status:        "new",
		CustomerName:  "=HYPERLINK(\"http://evil\")",
		CustomerPhone: "0550123456",
		WilayaCode:    16,
		Commune:       "Hydra",
		Address:       "Rue 1",
		DeliveryType:  "home",
		Items:         []OrderLineItem{{Label: "Parfum", Quantity: 1, UnitPriceDZD: 3000, LineTotalDZD: 3000}},
		SubtotalDZD:   3000,
		ShippingDZD:   400,
		TotalDZD:      3400,
		Notes:         "+SUM(A1:A2)",
		CreatedAt:     time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("AppendOrderRow failed: %v", err)
	}

	if gotAuth != "Bearer oauth-token-abc" {
		t.Fatalf("unexpected auth header: %q", gotAuth)
	}
	if !strings.Contains(gotPath, "/spreadsheets/sheet-123/values/") || !strings.HasSuffix(gotPath, ":append") {
		t.Fatalf("unexpected path: %q", gotPath)
	}
	if !strings.Contains(gotQuery, "valueInputOption=USER_ENTERED") || !strings.Contains(gotQuery, "insertDataOption=INSERT_ROWS") {
		t.Fatalf("unexpected query: %q", gotQuery)
	}
	if len(gotBody.Values) != 1 || len(gotBody.Values[0]) != 16 {
		t.Fatalf("expected 1 row of 16 columns, got %+v", gotBody.Values)
	}
	// Verify formula injection neutralization
	if gotBody.Values[0][3] != "'=HYPERLINK(\"http://evil\")" {
		t.Fatalf("customer name not sanitized: %v", gotBody.Values[0][3])
	}
	if gotBody.Values[0][14] != "'+SUM(A1:A2)" {
		t.Fatalf("notes not sanitized: %v", gotBody.Values[0][14])
	}
}

func TestGSheetsClientAppendOrderRow_ErrorClassification(t *testing.T) {
	srv403 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"message":"permission denied"}}`))
	}))
	defer srv403.Close()

	c403 := NewGSheetsClient(GSheetsClientConfig{BaseURL: srv403.URL, Timeout: time.Second})
	err := c403.AppendOrderRow(context.Background(), GSheetsStoreConfig{
		SpreadsheetID: "s1",
		AccessToken:   "tok",
	}, ExportOrder{OrderNumber: "ORD-1"})
	if !tracking.IsPermanentError(err) {
		t.Fatalf("expected PermanentError on 403, got %v", err)
	}

	srv503 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv503.Close()

	c503 := NewGSheetsClient(GSheetsClientConfig{BaseURL: srv503.URL, Timeout: time.Second})
	err = c503.AppendOrderRow(context.Background(), GSheetsStoreConfig{
		SpreadsheetID: "s1",
		AccessToken:   "tok",
	}, ExportOrder{OrderNumber: "ORD-1"})
	if err == nil || tracking.IsPermanentError(err) {
		t.Fatalf("expected retryable error on 503, got %v", err)
	}
}

type fakeGSheetsStore struct {
	order ExportOrder
	cfg   GSheetsStoreConfig
}

func (f *fakeGSheetsStore) LoadOrderAndGSheetsConfig(_ context.Context, _, _ string) (ExportOrder, GSheetsStoreConfig, error) {
	return f.order, f.cfg, nil
}

type fakeGSheetsAppender struct {
	calls int
}

func (f *fakeGSheetsAppender) AppendOrderRow(_ context.Context, _ GSheetsStoreConfig, _ ExportOrder) error {
	f.calls++
	return nil
}

func TestGSheetsOutboxHandler_SkipsUnconfiguredStore(t *testing.T) {
	store := &fakeGSheetsStore{
		order: ExportOrder{ID: "ord-1", StoreID: "store-1"},
		cfg:   GSheetsStoreConfig{StoreID: "store-1"}, // no spreadsheet configured
	}
	appender := &fakeGSheetsAppender{}

	handler := NewGSheetsOutboxHandler(store, appender, nil)
	err := handler(context.Background(), worker.OutboxEvent{
		ID:          "ev-1",
		TenantID:    "tenant-1",
		EventType:   OutboxEventGSheetsAppendOrder,
		AggregateID: "ord-1",
		Payload:     []byte(`{"order_id":"ord-1"}`),
	})
	if err != nil {
		t.Fatalf("expected nil error when unconfigured, got %v", err)
	}
	if appender.calls != 0 {
		t.Fatalf("expected 0 append calls, got %d", appender.calls)
	}
}

type fakeOrdersExportStore struct {
	orders     []ExportOrder
	lastFilter ExportOrdersFilter
}

func (f *fakeOrdersExportStore) StreamOrders(_ context.Context, filter ExportOrdersFilter, onOrder func(ExportOrder) error) error {
	f.lastFilter = filter
	for _, o := range f.orders {
		if err := onOrder(o); err != nil {
			return err
		}
	}
	return nil
}

func TestOrdersCSVExportHandler_ZRExpressAndMaystro(t *testing.T) {
	sampleOrders := []ExportOrder{
		{
			ID:            "o1",
			OrderNumber:   "ORD-101",
			Status:        "confirmed",
			CustomerName:  "Yasmine",
			CustomerPhone: "0551112233",
			WilayaCode:    16,
			Commune:       "Bab Ezzouar",
			Address:       "Cité 5 Juillet",
			DeliveryType:  "home",
			Items:         []OrderLineItem{{Label: "Sac Cuir", Variant: "Marron", Quantity: 2, UnitPriceDZD: 2000, LineTotalDZD: 4000}},
			TotalDZD:      4400,
			Notes:         "Appeler avant livraison",
		},
		{
			ID:            "o2",
			OrderNumber:   "ORD-102",
			Status:        "confirmed",
			CustomerName:  "=MALICIOUS",
			CustomerPhone: "0770998877",
			WilayaCode:    31,
			Commune:       "Oran",
			Address:       "",
			DeliveryType:  "stop_desk",
			Items:         []OrderLineItem{{Label: "Chaussures", Quantity: 1, UnitPriceDZD: 3500, LineTotalDZD: 3500}},
			TotalDZD:      3900,
		},
	}

	store := &fakeOrdersExportStore{orders: sampleOrders}
	handler := NewOrdersCSVExportHandler(store, nil)
	handler.now = func() time.Time { return time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC) }

	r := chi.NewRouter()
	handler.Mount(r)

	t.Run("unauthenticated returns 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/orders/export.csv", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d", rec.Code)
		}
	})

	t.Run("invalid format returns 400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/orders/export.csv?format=unknown", nil)
		req = req.WithContext(middleware.WithAuth(req.Context(), middleware.AuthClaims{UserID: "u1", TenantID: "t1"}))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
	})

	t.Run("zr_express format with UTF-8 BOM and filters", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/orders/export.csv?format=zr_express&status=confirmed&from=2026-05-01&to=2026-05-10", nil)
		req = req.WithContext(middleware.WithAuth(req.Context(), middleware.AuthClaims{UserID: "u1", TenantID: "t1"}))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
			t.Fatalf("unexpected content-type: %q", ct)
		}
		if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "orders-zr_express-20260510.csv") {
			t.Fatalf("unexpected content-disposition: %q", cd)
		}
		if store.lastFilter.TenantID != "t1" || store.lastFilter.Status != "confirmed" || store.lastFilter.From == nil || store.lastFilter.To == nil {
			t.Fatalf("unexpected filter passed to store: %+v", store.lastFilter)
		}

		body := rec.Body.Bytes()
		if !bytes.HasPrefix(body, utf8BOM) {
			t.Fatal("expected UTF-8 BOM prefix")
		}

		rows, err := csv.NewReader(bytes.NewReader(body[len(utf8BOM):])).ReadAll()
		if err != nil {
			t.Fatalf("parse csv: %v", err)
		}
		if len(rows) != 3 {
			t.Fatalf("expected header + 2 rows, got %d", len(rows))
		}
		if rows[0][0] != "Reference" || rows[0][10] != "Type Livraison" {
			t.Fatalf("unexpected ZR Express header: %v", rows[0])
		}
		if rows[1][4] != "16 - Alger" || rows[1][10] != "Domicile" || rows[1][9] != "4400" {
			t.Fatalf("unexpected row 1: %v", rows[1])
		}
		if rows[2][1] != "'=MALICIOUS" || rows[2][10] != "Stop Desk" || rows[2][6] != "Oran" {
			t.Fatalf("unexpected row 2: %v", rows[2])
		}
	})

	t.Run("maystro format", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/orders/export.csv?format=maystro", nil)
		req = req.WithContext(middleware.WithAuth(req.Context(), middleware.AuthClaims{UserID: "u1", TenantID: "t1"}))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		body := rec.Body.Bytes()
		rows, err := csv.NewReader(bytes.NewReader(body[len(utf8BOM):])).ReadAll()
		if err != nil {
			t.Fatalf("parse csv: %v", err)
		}
		if len(rows) != 3 {
			t.Fatalf("expected header + 2 rows, got %d", len(rows))
		}
		if rows[0][0] != "external_id" || rows[0][9] != "delivery_type" {
			t.Fatalf("unexpected Maystro header: %v", rows[0])
		}
		if rows[1][3] != "16" || rows[1][7] != "2" || rows[1][8] != "4400" || rows[1][9] != "home" {
			t.Fatalf("unexpected Maystro row 1: %v", rows[1])
		}
		if rows[2][3] != "31" || rows[2][9] != "stop_desk" {
			t.Fatalf("unexpected Maystro row 2: %v", rows[2])
		}
	})
}
