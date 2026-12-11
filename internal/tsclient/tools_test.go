package tsclient

import (
	"testing"
)

func TestParseNetcheck(t *testing.T) {
	sample := `2026/12/11 08:43:19 tshttpproxy: using proxy "http://127.0.0.1:7890"

Report:
	* Time: 2026-12-11T00:43:23.946413Z
	* UDP: true
	* IPv4: yes, 198.51.100.10:48252
	* IPv6: no, but OS has support
	* MappingVariesByDestIP: true
	* PortMapping:
	* CaptivePortal: false
	* Nearest DERP: custom-cn
	* DERP latency:
		- tok: 74ms    (Tokyo)
		-  cn: 24.8ms  (custom-cn)
		- sao:         (São Paulo)
`
	rep := ParseNetcheck(sample)
	if !rep.UDP || !rep.MappingVariesByDestIP || rep.NearestDERP != "custom-cn" {
		t.Fatalf("unexpected header fields: %+v", rep)
	}
	if rep.IPv4 != "yes, 198.51.100.10:48252" {
		t.Fatalf("unexpected IPv4: %q", rep.IPv4)
	}
	if len(rep.Regions) != 3 {
		t.Fatalf("got %d regions, want 3", len(rep.Regions))
	}
	// Must be sorted by latency ascending, unreachable last.
	if rep.Regions[0].Code != "cn" || rep.Regions[0].Name != "custom-cn" {
		t.Fatalf("expected fastest region 'cn', got %+v", rep.Regions[0])
	}
	if rep.Regions[1].Code != "tok" || rep.Regions[2].Code != "sao" || rep.Regions[2].Latency != 0 {
		t.Fatalf("unexpected order: %+v", rep.Regions)
	}
}

func TestParseServeStatus(t *testing.T) {
	empty, err := ParseServeStatus([]byte("{}\n"))
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty serve status: (%+v, %v)", empty, err)
	}

	raw := `{
		"TCP": {
			"8080": { "HTTP": true },
			"443": { "HTTPS": true }
		},
		"Web": {
			"my-mac.tail0000.ts.net:8080": {
				"Handlers": {
					"/": { "Proxy": "http://127.0.0.1:3000" }
				}
			},
			"my-mac.tail0000.ts.net:443": {
				"Handlers": {
					"/files": { "Path": "/tmp/share" }
				}
			}
		},
		"AllowFunnel": {
			"my-mac.tail0000.ts.net:443": true
		}
	}`
	entries, err := ParseServeStatus([]byte(raw))
	if err != nil || len(entries) != 2 {
		t.Fatalf("ParseServeStatus = (%+v, %v)", entries, err)
	}
	if entries[0].URL != "http://my-mac.tail0000.ts.net:8080/" || entries[0].Target != "http://127.0.0.1:3000" || entries[0].Funnel {
		t.Fatalf("unexpected entry[0]: %+v", entries[0])
	}
	if entries[1].URL != "https://my-mac.tail0000.ts.net/files" || entries[1].Target != "/tmp/share" || !entries[1].Funnel {
		t.Fatalf("unexpected entry[1]: %+v", entries[1])
	}
}
