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
