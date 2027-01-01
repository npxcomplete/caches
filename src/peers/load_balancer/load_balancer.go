// Package load_balancer discovers peers that share a load balancer.
//
// A load balancer hides its members, and so does a DNS record pointing at one.
// Rather than depend on any vendor's API, members find each other by sending
// requests to the load balancer themselves. Each request lands on some member,
// and the two swap everything they know about the membership. Repeating this
// spreads every address to every member, in a number of rounds that grows with
// the logarithm of the cluster size.
//
// This needs the load balancer to spread requests over its members, so session
// affinity must be off for the discovery path.
package load_balancer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/npxcomplete/caches/src/internal/peer_http"
)

// Options configures New.
type Options struct {
	// URL reaches Handler on some member via the shared DNS record and load
	// balancer, for example "https://api.example.com/internal/peers".
	URL string
	// Advertise is the "host:port" at which other members can reach this
	// process directly, without the load balancer.
	Advertise string
	// Secret is shared by all members. It is required because the handler is
	// reachable by whoever can reach the load balancer.
	Secret string

	// Probes is the number of requests sent per discovery. Defaults to 3.
	Probes int
	// TTL is how long a member is remembered without news of it. It should
	// cover several discovery intervals. Defaults to 5 minutes.
	TTL time.Duration
	// Client defaults to one that opens a new connection per request, as
	// connection reuse would keep reaching the same member.
	Client *http.Client
	// Clock defaults to time.Now.
	Clock func() time.Time
}

// Discovery implements peers.Discoverer.
type Discovery struct {
	options Options

	mut sync.Mutex
	// when each member was last known to be alive
	members map[string]time.Time
}

// message maps addresses to the milliseconds since they were known to be
// alive. Ages are used over timestamps so that clocks need not agree.
type message struct {
	Members map[string]int64 `json:"members"`
}

// New returns a discoverer for the members behind a load balancer. Every
// member must also serve Handler at the path named by URL.
func New(options Options) (*Discovery, error) {
	if options.URL == "" {
		return nil, errors.New("load_balancer: URL is required")
	}
	if host, port, err := net.SplitHostPort(options.Advertise); err != nil || host == "" || port == "" {
		return nil, fmt.Errorf("load_balancer: Advertise must be host:port, got %q", options.Advertise)
	}
	if options.Secret == "" {
		return nil, errors.New("load_balancer: Secret is required")
	}
	if options.Probes <= 0 {
		options.Probes = 3
	}
	if options.TTL <= 0 {
		options.TTL = 5 * time.Minute
	}
	if options.Client == nil {
		transport := peer_http.NewTransport()
		transport.DisableKeepAlives = true
		options.Client = &http.Client{Transport: transport, Timeout: 5 * time.Second}
	}
	if options.Clock == nil {
		options.Clock = time.Now
	}
	return &Discovery{options: options, members: map[string]time.Time{}}, nil
}

// Handler answers the probes of other members.
func (d *Discovery) Handler() http.Handler {
	return peer_http.Handler(d.options.Secret, func(in message) message {
		d.merge(in)
		return d.snapshot()
	})
}

// see peers.Discoverer for contract
func (d *Discovery) Peers(ctx context.Context) ([]string, error) {
	var failures []error
	for i := 0; i < d.options.Probes; i++ {
		var reply message
		if err := peer_http.Post(ctx, d.options.Client, d.options.URL, d.options.Secret, d.snapshot(), &reply); err != nil {
			failures = append(failures, fmt.Errorf("load_balancer: %w", err))
			continue
		}
		d.merge(reply)
	}
	found := []string{}
	for address := range d.snapshot().Members {
		if address != d.options.Advertise {
			found = append(found, address)
		}
	}
	sort.Strings(found)
	// One probe is enough to stay in touch.
	if len(failures) < d.options.Probes {
		return found, nil
	}
	return found, errors.Join(failures...)
}

// snapshot drops expired members and returns the rest, including ourselves.
func (d *Discovery) snapshot() message {
	d.mut.Lock()
	defer d.mut.Unlock()
	now := d.options.Clock()
	d.members[d.options.Advertise] = now
	out := message{Members: make(map[string]int64, len(d.members))}
	for address, alive := range d.members {
		age := now.Sub(alive)
		if age > d.options.TTL {
			delete(d.members, address)
			continue
		}
		out.Members[address] = age.Milliseconds()
	}
	return out
}

func (d *Discovery) merge(in message) {
	d.mut.Lock()
	defer d.mut.Unlock()
	now := d.options.Clock()
	for address, age := range in.Members {
		if age < 0 || age > d.options.TTL.Milliseconds() {
			continue
		}
		if _, _, err := net.SplitHostPort(address); err != nil {
			continue
		}
		alive := now.Add(-time.Duration(age) * time.Millisecond)
		if alive.After(d.members[address]) {
			d.members[address] = alive
		}
	}
}
