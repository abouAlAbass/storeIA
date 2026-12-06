package data

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

//go:embed dz-geo-v1.json
var dzGeoV1Raw []byte

// DZGeoDataset represents the compact 58-wilaya Algerian geographic reference.
type DZGeoDataset struct {
	Version int         `json:"version"`
	Wilayas []DZWilaya  `json:"wilayas"`
}

// DZWilaya represents one Algerian wilaya with FR/AR names, tariff zone, and communes.
type DZWilaya struct {
	Code     int16       `json:"code"`
	NameFR   string      `json:"name_fr"`
	NameAR   string      `json:"name_ar"`
	Zone     string      `json:"zone"`
	Communes []DZCommune `json:"communes"`
}

// DZCommune represents a commune inside a wilaya and whether Stop-Desk pickup is available.
type DZCommune struct {
	NameFR      string `json:"name_fr"`
	NameAR      string `json:"name_ar"`
	HasStopDesk bool   `json:"has_stopdesk"`
}

var (
	geoOnce    sync.Once
	geoDataset DZGeoDataset
	geoByCode  map[int16]DZWilaya
	geoErr     error
)

// DZGeoV1JSON returns the raw embedded bytes of data/dz-geo-v1.json for zero-allocation HTTP serving.
func DZGeoV1JSON() []byte {
	return dzGeoV1Raw
}

// LoadDZGeoV1 parses and caches the embedded 58-wilaya dataset in memory.
func LoadDZGeoV1() (DZGeoDataset, error) {
	geoOnce.Do(func() {
		if err := json.Unmarshal(dzGeoV1Raw, &geoDataset); err != nil {
			geoErr = fmt.Errorf("unmarshal dz-geo-v1.json: %w", err)
			return
		}
		geoByCode = make(map[int16]DZWilaya, len(geoDataset.Wilayas))
		for _, w := range geoDataset.Wilayas {
			geoByCode[w.Code] = w
		}
	})
	return geoDataset, geoErr
}

// LookupWilaya returns the DZWilaya for a code in [1..58].
func LookupWilaya(code int16) (DZWilaya, bool) {
	if _, err := LoadDZGeoV1(); err != nil {
		return DZWilaya{}, false
	}
	w, ok := geoByCode[code]
	return w, ok
}

// LookupCommune finds a commune by FR or AR name (case-insensitive, trimmed) inside a wilaya.
func LookupCommune(wilayaCode int16, communeName string) (DZCommune, bool) {
	w, ok := LookupWilaya(wilayaCode)
	if !ok {
		return DZCommune{}, false
	}
	needle := strings.TrimSpace(communeName)
	if needle == "" {
		return DZCommune{}, false
	}
	for _, c := range w.Communes {
		if strings.EqualFold(c.NameFR, needle) || strings.TrimSpace(c.NameAR) == needle {
			return c, true
		}
	}
	return DZCommune{}, false
}
