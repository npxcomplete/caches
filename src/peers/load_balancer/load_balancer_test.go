package load_balancer

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/npxcomplete/handwound"
	"github.com/stretchr/testify/assert"
)

// balancer forwards each request to a random member.
type balancer struct {
	mut     sync.Mutex
	rng     *rand.Rand
	members []*Discovery
}

func (b *balancer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mut.Lock()
	if len(b.members) == 0 {
		b.mut.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	member := b.members[b.rng.Intn(len(b.members))]
	b.mut.Unlock()
	member.Handler().ServeHTTP(w, r)
}

func Test_MembersFindEachOther(t *testing.T) {
	// Given members that only know the address of their shared load balancer
	const size = 20
	clock := handwound.NewFixedClock(time.Unix(1e9, 0))
	b := &balancer{rng: rand.New(rand.NewSource(1))}
	server := httptest.NewServer(b)
	defer server.Close()
	var all []*Discovery
	for i := 0; i < size; i++ {
		d, err := New(Options{
			URL: server.URL, Advertise: fmt.Sprintf("10.0.0.%d:80", i), Secret: "s", Clock: clock.Now,
		})
		assert.Nil(t, err)
		all = append(all, d)
	}

	// When the load balancer has no members to offer
	// Then that is an error
	_, err := all[0].Peers(context.Background())
	assert.NotNil(t, err, "nothing is behind the load balancer yet")

	round := func(members []*Discovery) (found [][]string) {
		for _, d := range members {
			peers, err := d.Peers(context.Background())
			assert.Nil(t, err)
			assert.NotContains(t, peers, d.options.Advertise)
			found = append(found, peers)
		}
		return found
	}
	// When every member looks for peers a few times, landing on random others
	b.members = all
	for i := 0; i < 4; i++ {
		round(all)
	}
	// Then each has learned of all the others, despite never being given a list
	for _, peers := range round(all) {
		assert.Equal(t, size-1, len(peers))
	}

	// When some members leave and enough time passes
	b.members = all[:size/2]
	for i := 0; i < 15; i++ {
		clock.Advance(30 * time.Second)
		round(b.members)
	}
	// Then they are forgotten, while those that remain are not
	for _, peers := range round(b.members) {
		assert.Equal(t, size/2-1, len(peers))
	}
}

func Test_StrangersAreRejected(t *testing.T) {
	// Given a member that the public can reach through the load balancer
	victim, err := New(Options{URL: "unused", Advertise: "10.0.0.1:80", Secret: "right"})
	assert.Nil(t, err)
	server := httptest.NewServer(victim.Handler())
	defer server.Close()
	// When someone without the shared secret announces themselves
	stranger, err := New(Options{URL: server.URL, Advertise: "10.0.0.2:80", Secret: "wrong"})
	assert.Nil(t, err)
	_, err = stranger.Peers(context.Background())
	// Then they are refused and do not become a peer, as peers are sent
	// consumption data and the secret
	assert.NotNil(t, err)
	assert.Equal(t, 1, len(victim.snapshot().Members))
}

func Test_OptionsAreValidated(t *testing.T) {
	// Given settings that lack a URL, a usable address to advertise, or a secret
	// When creating the discovery
	for _, options := range []Options{
		{Advertise: "a:1", Secret: "s"},
		{URL: "http://lb", Advertise: "a", Secret: "s"},
		{URL: "http://lb", Advertise: ":1", Secret: "s"},
		{URL: "http://lb", Advertise: "a:1"},
	} {
		_, err := New(options)
		// Then it fails at startup, rather than never find any peers
		assert.NotNil(t, err)
	}
}
