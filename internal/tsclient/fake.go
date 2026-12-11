package tsclient

import (
	"context"
	"fmt"
	"net/netip"
)

// Fake is an in-memory Client for tests.
type Fake struct {
	SelfPeer  Peer
	PeerList  []Peer
	WhoIsErr  error
}

func (f *Fake) Self(context.Context) (Peer, error) { return f.SelfPeer, nil }

func (f *Fake) Peers(context.Context) ([]Peer, error) { return f.PeerList, nil }

func (f *Fake) WhoIs(_ context.Context, ip netip.Addr) (Peer, error) {
	if f.WhoIsErr != nil {
		return Peer{}, f.WhoIsErr
	}
	for _, p := range append([]Peer{f.SelfPeer}, f.PeerList...) {
		for _, pip := range p.IPs {
			if pip == ip.Unmap() {
				return p, nil
			}
		}
	}
	return Peer{}, fmt.Errorf("whois %s: unknown node", ip)
}

func (f *Fake) Ping(_ context.Context, ip netip.Addr) (PingResult, error) {
	return PingResult{Direct: true, Endpoint: ip.String() + ":41641"}, nil
}

func (f *Fake) Netcheck(context.Context) (NetcheckReport, error) {
	return NetcheckReport{UDP: true, IPv4: "yes", NearestDERP: "fake"}, nil
}

func (f *Fake) DERPNodeIPs(context.Context) (map[string]string, error) { return nil, nil }

func (f *Fake) ServeStatus(context.Context) ([]ServeEntry, error) { return nil, nil }
func (f *Fake) ServeStart(context.Context, string, int, bool) error { return nil }
func (f *Fake) ServeReset(context.Context) error                  { return nil }
func (f *Fake) WhoIsDetail(_ context.Context, ip netip.Addr) (PeerDetail, error) {
	p, err := f.WhoIs(context.Background(), ip)
	return PeerDetail{Peer: p}, err
}
