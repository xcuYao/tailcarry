// Package geo provides geographic coordinates for Tailscale DERP regions,
// compact world coastline geometry for 3D globe rendering, and cached GeoIP
// resolution for the local public IP and custom DERP relays.
package geo

import "strings"

// Coord represents a geographic point in decimal degrees.
type Coord struct {
	Lat  float64
	Lon  float64
	City string
}

// officialDERPCoords maps official Tailscale DERP region codes to city coordinates.
var officialDERPCoords = map[string]Coord{
	"nyc": {40.71, -74.01, "New York City"},
	"sfo": {37.77, -122.42, "San Francisco"},
	"sin": {1.35, 103.82, "Singapore"},
	"fra": {50.11, 8.68, "Frankfurt"},
	"syd": {-33.87, 151.21, "Sydney"},
	"blr": {12.97, 77.59, "Bangalore"},
	"tok": {35.68, 139.69, "Tokyo"},
	"lhr": {51.51, -0.13, "London"},
	"dfw": {32.78, -96.80, "Dallas"},
	"sea": {47.61, -122.33, "Seattle"},
	"sao": {-23.55, -46.63, "São Paulo"},
	"gru": {-23.55, -46.63, "São Paulo"},
	"ord": {41.88, -87.63, "Chicago"},
	"den": {39.74, -104.99, "Denver"},
	"lax": {34.05, -118.24, "Los Angeles"},
	"mia": {25.76, -80.19, "Miami"},
	"iad": {39.04, -77.49, "Ashburn"},
	"yyz": {43.65, -79.38, "Toronto"},
	"par": {48.86, 2.35, "Paris"},
	"mad": {40.42, -3.70, "Madrid"},
	"hkg": {22.32, 114.17, "Hong Kong"},
	"hnl": {21.31, -157.86, "Honolulu"},
	"waw": {52.23, 21.01, "Warsaw"},
	"dxb": {25.20, 55.27, "Dubai"},
	"jnb": {-26.20, 28.05, "Johannesburg"},
	"nbo": {-1.29, 36.82, "Nairobi"},
	"ams": {52.37, 4.90, "Amsterdam"},
	"hel": {60.17, 24.94, "Helsinki"},
	"nue": {49.45, 11.08, "Nuremberg"},
	"osl": {59.91, 10.75, "Oslo"},
	"sof": {42.70, 23.32, "Sofia"},
	"bom": {19.08, 72.88, "Mumbai"},
	"maa": {13.08, 80.27, "Chennai"},
	"cgk": {-6.21, 106.85, "Jakarta"},
	"tpe": {25.03, 121.57, "Taipei"},
	"icn": {37.57, 126.98, "Seoul"},
	"qro": {20.59, -100.39, "Querétaro"},
	"bog": {4.71, -74.07, "Bogotá"},
	"scl": {-33.45, -70.67, "Santiago"},
	"atl": {33.75, -84.39, "Atlanta"},
	"bos": {42.36, -71.06, "Boston"},
	"sjc": {37.34, -121.89, "San Jose"},
	"mel": {-37.81, 144.96, "Melbourne"},
	"akl": {-36.85, 174.76, "Auckland"},
	"zrh": {47.37, 8.54, "Zurich"},
	"mil": {45.46, 9.19, "Milan"},
	"arn": {59.33, 18.07, "Stockholm"},
	"dub": {53.35, -6.26, "Dublin"},
	"lis": {38.72, -9.14, "Lisbon"},
	"vie": {48.21, 16.37, "Vienna"},
	"prg": {50.08, 14.44, "Prague"},
	"ist": {41.01, 28.98, "Istanbul"},
	"bkk": {13.76, 100.50, "Bangkok"},
	"kul": {3.14, 101.69, "Kuala Lumpur"},
	"mnl": {14.60, 120.98, "Manila"},
	"osa": {34.69, 135.50, "Osaka"},
	"pek": {39.90, 116.41, "Beijing"},
	"sha": {31.23, 121.47, "Shanghai"},
	"szx": {22.54, 114.06, "Shenzhen"},
	"can": {23.13, 113.26, "Guangzhou"},
	"hgh": {30.27, 120.15, "Hangzhou"},
	"ctu": {30.57, 104.07, "Chengdu"},
}

// LookupDERP resolves an official Tailscale DERP code or region name to coordinates.
func LookupDERP(code, name string) (Coord, bool) {
	c := strings.ToLower(strings.TrimSpace(code))
	if coord, ok := officialDERPCoords[c]; ok {
		return coord, true
	}
	lowName := strings.ToLower(strings.TrimSpace(name))
	if lowName != "" {
		for _, coord := range officialDERPCoords {
			if strings.Contains(lowName, strings.ToLower(coord.City)) {
				return coord, true
			}
		}
	}
	return Coord{}, false
}
