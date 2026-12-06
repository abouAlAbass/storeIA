package data

import "testing"

func TestDZGeoV1Integrity(t *testing.T) {
	ds, err := LoadDZGeoV1()
	if err != nil {
		t.Fatalf("LoadDZGeoV1 failed: %v", err)
	}
	if ds.Version != 1 {
		t.Fatalf("expected version 1, got %d", ds.Version)
	}
	if len(ds.Wilayas) != 58 {
		t.Fatalf("expected 58 wilayas, got %d", len(ds.Wilayas))
	}

	validZones := map[string]bool{
		"centre":         true,
		"nord":           true,
		"hauts_plateaux": true,
		"sud":            true,
		"grand_sud":      true,
	}

	for i, w := range ds.Wilayas {
		expectedCode := int16(i + 1)
		if w.Code != expectedCode {
			t.Errorf("wilaya index %d: expected code %d, got %d", i, expectedCode, w.Code)
		}
		if w.NameFR == "" || w.NameAR == "" {
			t.Errorf("wilaya %d missing FR or AR name", w.Code)
		}
		if !validZones[w.Zone] {
			t.Errorf("wilaya %d has invalid zone %q", w.Code, w.Zone)
		}
		if len(w.Communes) == 0 {
			t.Errorf("wilaya %d has no communes", w.Code)
		}
		hasAnyStopDesk := false
		for j, c := range w.Communes {
			if c.NameFR == "" || c.NameAR == "" {
				t.Errorf("wilaya %d commune[%d] missing FR or AR name", w.Code, j)
			}
			if c.HasStopDesk {
				hasAnyStopDesk = true
			}
		}
		if !hasAnyStopDesk {
			t.Errorf("wilaya %d should have at least one stop-desk commune (chef-lieu)", w.Code)
		}
	}

	// Verify LookupCommune works for both FR and AR names.
	c, ok := LookupCommune(16, "Bab Ezzouar")
	if !ok || !c.HasStopDesk {
		t.Errorf("expected Bab Ezzouar in wilaya 16 with has_stopdesk=true, got %+v (ok=%v)", c, ok)
	}
	c2, ok := LookupCommune(16, "براقي")
	if !ok || c2.HasStopDesk {
		t.Errorf("expected Baraki (براقي) in wilaya 16 with has_stopdesk=false, got %+v (ok=%v)", c2, ok)
	}
}
