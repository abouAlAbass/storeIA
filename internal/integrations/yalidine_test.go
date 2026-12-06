package integrations

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"storestore/internal/tracking"
	"storestore/internal/worker"
)

func TestYalidineClientCreateParcel_Success(t *testing.T) {
	var gotAPIID, gotAPIToken, gotIdemKey string
	var gotParcels []YalidineParcelRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/parcels/" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		gotAPIID = r.Header.Get("X-API-ID")
		gotAPIToken = r.Header.Get("X-API-TOKEN")
		gotIdemKey = r.Header.Get("Idempotency-Key")
		if err := json.NewDecoder(r.Body).Decode(&gotParcels); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ORD-2026-001":{"success":true,"tracking":"yal-ABC123","label":"https://yalidine.app/label/1","import_id":42}}`))
	}))
	defer srv.Close()

	client := NewYalidineClient(YalidineClientConfig{
		BaseURL: srv.URL,
		Timeout: 2 * time.Second,
	})

	parcelReq, err := BuildYalidineParcelRequest(YalidineOrderRecord{
		ID:            "ord-uuid-1",
		OrderNumber:   "ORD-2026-001",
		CustomerName:  "Karim Benali",
		CustomerPhone: "0550123456",
		WilayaCode:    31,
		Commune:       "Oran",
		Address:       "Rue Larbi Ben M'hidi",
		DeliveryType:  "stop_desk",
		Items: []OrderLineItem{
			{Label: "Montre Sport", Variant: "Noir", Quantity: 2, UnitPriceDZD: 2500, LineTotalDZD: 5000},
		},
		TotalDZD: 5400,
	}, 16, 3101)
	if err != nil {
		t.Fatalf("BuildYalidineParcelRequest failed: %v", err)
	}

	res, err := client.CreateParcel(context.Background(), YalidineCredentials{
		APIID:    "api-id-1",
		APIToken: "api-tok-1",
	}, parcelReq, "yalidine.create_parcel:ord-uuid-1")
	if err != nil {
		t.Fatalf("CreateParcel failed: %v", err)
	}

	if gotAPIID != "api-id-1" || gotAPIToken != "api-tok-1" {
		t.Fatalf("unexpected auth headers: id=%q token=%q", gotAPIID, gotAPIToken)
	}
	if gotIdemKey != "yalidine.create_parcel:ord-uuid-1" {
		t.Fatalf("unexpected Idempotency-Key: %q", gotIdemKey)
	}
	if len(gotParcels) != 1 {
		t.Fatalf("expected 1 parcel, got %d", len(gotParcels))
	}
	if gotParcels[0].FromWilayaName != "Alger" || gotParcels[0].ToWilayaName != "Oran" {
		t.Fatalf("unexpected wilayas: from=%q to=%q", gotParcels[0].FromWilayaName, gotParcels[0].ToWilayaName)
	}
	if !gotParcels[0].IsStopDesk || gotParcels[0].StopDeskID != 3101 || !gotParcels[0].FreeShipping {
		t.Fatalf("unexpected parcel flags: %+v", gotParcels[0])
	}
	if res.TrackingID != "yal-ABC123" || res.ImportID != 42 {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestYalidineClientCreateParcel_ErrorClassificationAndTimeout(t *testing.T) {
	t.Run("401 unauthorized is permanent", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid credentials"}`))
		}))
		defer srv.Close()

		client := NewYalidineClient(YalidineClientConfig{BaseURL: srv.URL, Timeout: time.Second})
		_, err := client.CreateParcel(context.Background(), YalidineCredentials{APIID: "id", APIToken: "bad"}, YalidineParcelRequest{OrderID: "ORD-1"}, "k1")
		if err == nil {
			t.Fatal("expected error")
		}
		if !tracking.IsPermanentError(err) {
			t.Fatalf("expected PermanentError for 401, got %T: %v", err, err)
		}
	})

	t.Run("503 service unavailable is retryable", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`temporarily unavailable`))
		}))
		defer srv.Close()

		client := NewYalidineClient(YalidineClientConfig{BaseURL: srv.URL, Timeout: time.Second})
		_, err := client.CreateParcel(context.Background(), YalidineCredentials{APIID: "id", APIToken: "tok"}, YalidineParcelRequest{OrderID: "ORD-1"}, "k2")
		if err == nil {
			t.Fatal("expected error")
		}
		if tracking.IsPermanentError(err) {
			t.Fatalf("expected retryable error for 503, got permanent: %v", err)
		}
	})

	t.Run("timeout is retryable", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(150 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		client := NewYalidineClient(YalidineClientConfig{BaseURL: srv.URL, Timeout: 30 * time.Millisecond})
		_, err := client.CreateParcel(context.Background(), YalidineCredentials{APIID: "id", APIToken: "tok"}, YalidineParcelRequest{OrderID: "ORD-1"}, "k3")
		if err == nil {
			t.Fatal("expected timeout error")
		}
		if tracking.IsPermanentError(err) {
			t.Fatalf("expected retryable timeout error, got permanent: %v", err)
		}
	})
}

type fakeYalidineStore struct {
	order         YalidineOrderRecord
	creds         YalidineCredentials
	savedTracking string
}

func (f *fakeYalidineStore) LoadOrderAndCredentials(_ context.Context, _, _ string) (YalidineOrderRecord, YalidineCredentials, error) {
	return f.order, f.creds, nil
}

func (f *fakeYalidineStore) SaveTrackingID(_ context.Context, _, _, trackingID string) error {
	f.savedTracking = trackingID
	return nil
}

type fakeYalidineCreator struct {
	calls  int
	result YalidineParcelResult
	err    error
}

func (f *fakeYalidineCreator) CreateParcel(_ context.Context, _ YalidineCredentials, _ YalidineParcelRequest, _ string) (YalidineParcelResult, error) {
	f.calls++
	return f.result, f.err
}

func TestYalidineOutboxHandler_IdempotencyAndSuccess(t *testing.T) {
	store := &fakeYalidineStore{
		order: YalidineOrderRecord{
			ID:            "ord-1",
			OrderNumber:   "ORD-100",
			CustomerName:  "Amine",
			CustomerPhone: "0661234567",
			WilayaCode:    16,
			Commune:       "Hydra",
			DeliveryType:  "home",
			TotalDZD:      3200,
		},
		creds: YalidineCredentials{
			APIID:        "id",
			APIToken:     "tok",
			FromWilayaID: 16,
		},
	}
	creator := &fakeYalidineCreator{
		result: YalidineParcelResult{TrackingID: "yal-999"},
	}

	handler := NewYalidineOutboxHandler(store, creator, nil)
	ev := worker.OutboxEvent{
		ID:             "ev-1",
		TenantID:       "tenant-1",
		IdempotencyKey: YalidineIdempotencyKey("ord-1"),
		EventType:      OutboxEventYalidineCreateParcel,
		AggregateID:    "ord-1",
		Payload:        []byte(`{"order_id":"ord-1"}`),
	}

	if err := handler(context.Background(), ev); err != nil {
		t.Fatalf("handler failed: %v", err)
	}
	if creator.calls != 1 || store.savedTracking != "yal-999" {
		t.Fatalf("expected 1 call and saved tracking yal-999, got calls=%d tracking=%q", creator.calls, store.savedTracking)
	}

	// Simulate duplicate delivery when order already has tracking ID -> must skip API call.
	store.order.YalidineTrackingID = "yal-999"
	if err := handler(context.Background(), ev); err != nil {
		t.Fatalf("idempotent replay failed: %v", err)
	}
	if creator.calls != 1 {
		t.Fatalf("expected creator not to be called again on replay, got calls=%d", creator.calls)
	}
}
