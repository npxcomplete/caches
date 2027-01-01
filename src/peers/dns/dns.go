// Package dns discovers peers that are published behind a shared DNS record.
//
// This covers records that resolve to the members themselves: round robin
// A/AAAA records, SRV records, Consul, Cloud Map, or a Kubernetes headless
// service. A record that resolves to a load balancer hides its members, use
// the load_balancer package for those.
package dns

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
)

// Resolver is the subset of *net.Resolver that is used.
type Resolver interface {
	LookupHost(ctx context.Context, host string) ([]string, error)
	LookupSRV(ctx context.Context, service, proto, name string) (string, []*net.SRV, error)
}

// Options configures New.
type Options struct {
	// Name is the DNS record shared by all members.
	Name string
	// Port that members listen on. When zero, Name is looked up as an SRV
	// record which supplies both hosts and ports.
	Port int
	// Resolver defaults to net.DefaultResolver.
	Resolver Resolver
}

// Discovery implements peers.Discoverer.
type Discovery struct{ options Options }

// New returns a discoverer for the members behind a DNS record.
func New(options Options) (*Discovery, error) {
	if options.Name == "" {
		return nil, errors.New("dns: Name is required")
	}
	if options.Port < 0 || options.Port > 65535 {
		return nil, errors.New("dns: Port is out of range")
	}
	if options.Resolver == nil {
		options.Resolver = net.DefaultResolver
	}
	return &Discovery{options}, nil
}

// see peers.Discoverer for contract
func (d *Discovery) Peers(ctx context.Context) ([]string, error) {
	if d.options.Port != 0 {
		hosts, err := d.options.Resolver.LookupHost(ctx, d.options.Name)
		return join(hosts, d.options.Port), err
	}
	// LookupSRV returns the valid records along with an error if only some of
	// them were malformed, which matches our own contract.
	_, records, err := d.options.Resolver.LookupSRV(ctx, "", "", d.options.Name)
	var found []string
	for _, record := range records {
		found = append(found, join([]string{strings.TrimSuffix(record.Target, ".")}, int(record.Port))...)
	}
	return found, err
}

func join(hosts []string, port int) []string {
	found := make([]string, 0, len(hosts))
	for _, host := range hosts {
		found = append(found, net.JoinHostPort(host, strconv.Itoa(port)))
	}
	return found
}
