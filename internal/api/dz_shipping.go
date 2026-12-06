package api

// ShippingRateDefault defines the default Algerian COD shipping tariff for one wilaya.
type ShippingRateDefault struct {
	WilayaCode     int16
	WilayaName     string
	HomeFeeDZD     int32
	StopDeskFeeDZD int32
}

// DefaultDZShippingRates returns the default 58-wilaya Algerian shipping grid
// seeded automatically whenever a new seller store is created.
func DefaultDZShippingRates() []ShippingRateDefault {
	return []ShippingRateDefault{
		{WilayaCode: 1, WilayaName: "Adrar", HomeFeeDZD: 1100, StopDeskFeeDZD: 700},
		{WilayaCode: 2, WilayaName: "Chlef", HomeFeeDZD: 650, StopDeskFeeDZD: 400},
		{WilayaCode: 3, WilayaName: "Laghouat", HomeFeeDZD: 850, StopDeskFeeDZD: 550},
		{WilayaCode: 4, WilayaName: "Oum El Bouaghi", HomeFeeDZD: 700, StopDeskFeeDZD: 450},
		{WilayaCode: 5, WilayaName: "Batna", HomeFeeDZD: 700, StopDeskFeeDZD: 450},
		{WilayaCode: 6, WilayaName: "Béjaïa", HomeFeeDZD: 650, StopDeskFeeDZD: 400},
		{WilayaCode: 7, WilayaName: "Biskra", HomeFeeDZD: 800, StopDeskFeeDZD: 500},
		{WilayaCode: 8, WilayaName: "Béchar", HomeFeeDZD: 1050, StopDeskFeeDZD: 650},
		{WilayaCode: 9, WilayaName: "Blida", HomeFeeDZD: 500, StopDeskFeeDZD: 350},
		{WilayaCode: 10, WilayaName: "Bouira", HomeFeeDZD: 600, StopDeskFeeDZD: 400},
		{WilayaCode: 11, WilayaName: "Tamanrasset", HomeFeeDZD: 1500, StopDeskFeeDZD: 950},
		{WilayaCode: 12, WilayaName: "Tébessa", HomeFeeDZD: 750, StopDeskFeeDZD: 450},
		{WilayaCode: 13, WilayaName: "Tlemcen", HomeFeeDZD: 750, StopDeskFeeDZD: 450},
		{WilayaCode: 14, WilayaName: "Tiaret", HomeFeeDZD: 700, StopDeskFeeDZD: 450},
		{WilayaCode: 15, WilayaName: "Tizi Ouzou", HomeFeeDZD: 600, StopDeskFeeDZD: 400},
		{WilayaCode: 16, WilayaName: "Alger", HomeFeeDZD: 400, StopDeskFeeDZD: 300},
		{WilayaCode: 17, WilayaName: "Djelfa", HomeFeeDZD: 800, StopDeskFeeDZD: 500},
		{WilayaCode: 18, WilayaName: "Jijel", HomeFeeDZD: 700, StopDeskFeeDZD: 450},
		{WilayaCode: 19, WilayaName: "Sétif", HomeFeeDZD: 650, StopDeskFeeDZD: 400},
		{WilayaCode: 20, WilayaName: "Saïda", HomeFeeDZD: 750, StopDeskFeeDZD: 450},
		{WilayaCode: 21, WilayaName: "Skikda", HomeFeeDZD: 700, StopDeskFeeDZD: 450},
		{WilayaCode: 22, WilayaName: "Sidi Bel Abbès", HomeFeeDZD: 700, StopDeskFeeDZD: 450},
		{WilayaCode: 23, WilayaName: "Annaba", HomeFeeDZD: 700, StopDeskFeeDZD: 450},
		{WilayaCode: 24, WilayaName: "Guelma", HomeFeeDZD: 700, StopDeskFeeDZD: 450},
		{WilayaCode: 25, WilayaName: "Constantine", HomeFeeDZD: 650, StopDeskFeeDZD: 400},
		{WilayaCode: 26, WilayaName: "Médéa", HomeFeeDZD: 600, StopDeskFeeDZD: 400},
		{WilayaCode: 27, WilayaName: "Mostaganem", HomeFeeDZD: 700, StopDeskFeeDZD: 450},
		{WilayaCode: 28, WilayaName: "M'Sila", HomeFeeDZD: 700, StopDeskFeeDZD: 450},
		{WilayaCode: 29, WilayaName: "Mascara", HomeFeeDZD: 700, StopDeskFeeDZD: 450},
		{WilayaCode: 30, WilayaName: "Ouargla", HomeFeeDZD: 950, StopDeskFeeDZD: 600},
		{WilayaCode: 31, WilayaName: "Oran", HomeFeeDZD: 650, StopDeskFeeDZD: 400},
		{WilayaCode: 32, WilayaName: "El Bayadh", HomeFeeDZD: 900, StopDeskFeeDZD: 550},
		{WilayaCode: 33, WilayaName: "Illizi", HomeFeeDZD: 1500, StopDeskFeeDZD: 950},
		{WilayaCode: 34, WilayaName: "Bordj Bou Arréridj", HomeFeeDZD: 650, StopDeskFeeDZD: 400},
		{WilayaCode: 35, WilayaName: "Boumerdès", HomeFeeDZD: 500, StopDeskFeeDZD: 350},
		{WilayaCode: 36, WilayaName: "El Tarf", HomeFeeDZD: 750, StopDeskFeeDZD: 450},
		{WilayaCode: 37, WilayaName: "Tindouf", HomeFeeDZD: 1500, StopDeskFeeDZD: 950},
		{WilayaCode: 38, WilayaName: "Tissemsilt", HomeFeeDZD: 700, StopDeskFeeDZD: 450},
		{WilayaCode: 39, WilayaName: "El Oued", HomeFeeDZD: 900, StopDeskFeeDZD: 550},
		{WilayaCode: 40, WilayaName: "Khenchela", HomeFeeDZD: 750, StopDeskFeeDZD: 450},
		{WilayaCode: 41, WilayaName: "Souk Ahras", HomeFeeDZD: 750, StopDeskFeeDZD: 450},
		{WilayaCode: 42, WilayaName: "Tipaza", HomeFeeDZD: 500, StopDeskFeeDZD: 350},
		{WilayaCode: 43, WilayaName: "Mila", HomeFeeDZD: 700, StopDeskFeeDZD: 450},
		{WilayaCode: 44, WilayaName: "Aïn Defla", HomeFeeDZD: 600, StopDeskFeeDZD: 400},
		{WilayaCode: 45, WilayaName: "Naâma", HomeFeeDZD: 900, StopDeskFeeDZD: 550},
		{WilayaCode: 46, WilayaName: "Aïn Témouchent", HomeFeeDZD: 700, StopDeskFeeDZD: 450},
		{WilayaCode: 47, WilayaName: "Ghardaïa", HomeFeeDZD: 900, StopDeskFeeDZD: 550},
		{WilayaCode: 48, WilayaName: "Relizane", HomeFeeDZD: 700, StopDeskFeeDZD: 450},
		{WilayaCode: 49, WilayaName: "Timimoun", HomeFeeDZD: 1150, StopDeskFeeDZD: 750},
		{WilayaCode: 50, WilayaName: "Bordj Badji Mokhtar", HomeFeeDZD: 1500, StopDeskFeeDZD: 950},
		{WilayaCode: 51, WilayaName: "Ouled Djellal", HomeFeeDZD: 850, StopDeskFeeDZD: 550},
		{WilayaCode: 52, WilayaName: "Béni Abbès", HomeFeeDZD: 1100, StopDeskFeeDZD: 700},
		{WilayaCode: 53, WilayaName: "In Salah", HomeFeeDZD: 1400, StopDeskFeeDZD: 900},
		{WilayaCode: 54, WilayaName: "In Guezzam", HomeFeeDZD: 1500, StopDeskFeeDZD: 950},
		{WilayaCode: 55, WilayaName: "Touggourt", HomeFeeDZD: 900, StopDeskFeeDZD: 550},
		{WilayaCode: 56, WilayaName: "Djanet", HomeFeeDZD: 1500, StopDeskFeeDZD: 950},
		{WilayaCode: 57, WilayaName: "El M'Ghair", HomeFeeDZD: 900, StopDeskFeeDZD: 550},
		{WilayaCode: 58, WilayaName: "El Meniaa", HomeFeeDZD: 1000, StopDeskFeeDZD: 650},
	}
}
