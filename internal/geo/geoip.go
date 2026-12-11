package geo

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

var (
	geoCacheMu sync.RWMutex
	geoCache   = map[string]Coord{}
)

// ExtractIPv4 extracts the first valid public IPv4 address from a netcheck string
// such as "yes, 203.0.113.10:28653" or a bare IP/host:port string.
func ExtractIPv4(raw string) string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ' ' || r == ',' || r == '\t' || r == '(' || r == ')'
	})
	for _, f := range fields {
		cand := f
		if host, _, err := net.SplitHostPort(f); err == nil {
			cand = host
		}
		if addr, err := netip.ParseAddr(cand); err == nil && addr.Is4() && !addr.IsPrivate() && !addr.IsLoopback() {
			return addr.String()
		}
	}
	return ""
}

// LookupIP resolves a public IP address to approximate city coordinates using a
// lightweight GeoIP endpoint, with in-memory caching.
func LookupIP(ctx context.Context, ip string) (Coord, error) {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return Coord{}, fmt.Errorf("empty ip")
	}
	geoCacheMu.RLock()
	if c, ok := geoCache[ip]; ok {
		geoCacheMu.RUnlock()
		return c, nil
	}
	geoCacheMu.RUnlock()

	c, err := lookupIPFromURL(ctx, "http://ip-api.com/json/"+ip+"?fields=status,lat,lon,city,countryCode", ip)
	if err != nil {
		c, err = lookupIPWhoIs(ctx, "https://ipwho.is/"+ip)
		if err != nil {
			return Coord{}, err
		}
	}

	geoCacheMu.Lock()
	geoCache[ip] = c
	geoCacheMu.Unlock()
	return c, nil
}

func lookupIPFromURL(ctx context.Context, url, _ string) (Coord, error) {
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, url, nil)
	if err != nil {
		return Coord{}, err
	}
	req.Header.Set("User-Agent", "tailcarry-desktop")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Coord{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Coord{}, fmt.Errorf("geoip HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Status      string  `json:"status"`
		Lat         float64 `json:"lat"`
		Lon         float64 `json:"lon"`
		City        string  `json:"city"`
		CountryCode string  `json:"countryCode"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return Coord{}, err
	}
	if payload.Status != "success" || (payload.Lat == 0 && payload.Lon == 0) {
		return Coord{}, fmt.Errorf("geoip lookup failed")
	}
	city := payload.City
	if city == "" {
		city = payload.CountryCode
	}
	return Coord{Lat: payload.Lat, Lon: payload.Lon, City: city}, nil
}

func lookupIPWhoIs(ctx context.Context, url string) (Coord, error) {
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, url, nil)
	if err != nil {
		return Coord{}, err
	}
	req.Header.Set("User-Agent", "tailcarry-desktop")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Coord{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Coord{}, fmt.Errorf("ipwho.is HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Success     bool    `json:"success"`
		Latitude    float64 `json:"latitude"`
		Longitude   float64 `json:"longitude"`
		City        string  `json:"city"`
		CountryCode string  `json:"country_code"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return Coord{}, err
	}
	if !payload.Success || (payload.Latitude == 0 && payload.Longitude == 0) {
		return Coord{}, fmt.Errorf("ipwho.is failed")
	}
	city := payload.City
	if city == "" {
		city = payload.CountryCode
	}
	return Coord{Lat: payload.Latitude, Lon: payload.Longitude, City: city}, nil
}
