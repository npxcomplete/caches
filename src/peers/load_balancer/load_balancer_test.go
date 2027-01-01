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

	"github.com/stretchr/testify/assert"
)

// balancer forwards each request to a random member.
type balancer struct {
	mut     sync.Mutex
	rng     *rand.Rand
	now     time.Time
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

func (b *balancer) clock() time.Time {
	b.mut.Lock()
	defer b.mut.Unlock()
	return b.now
}

func Test_MembersFindEachOther(t *testing.T) {
	const size = 20
	b := &balancer{rng: rand.New(rand.NewSource(1)), now: time.Unix(1e9, 0)}
	server := httptest.NewServer(b)
	defer server.Close()
	var all []*Discovery
	for i := 0; i < size; i++ {
		d, err := New(Options{
			URL: server.URL, Advertise: fmt.Sprintf("10.0.0.%d:80", i), Secret: "s", Clock: b.clock,
		})
		assert.Nil(t, err)
		all = append(all, d)
	}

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
	b.members = all
	for i := 0; i < 4; i++ {
		round(all)
	}
	for _, peers := range round(all) {
		assert.Equal(t, size-1, len(peers))
	}

	// Members that leave are forgotten, the others are not.
	b.members = all[:size/2]
	for i := 0; i < 15; i++ {
		b.mut.Lock()
		b.now = b.now.Add(30 * time.Second)
		b.mut.Unlock()
		round(b.members)
	}
	for _, peers := range round(b.members) {
		assert.Equal(t, size/2-1, len(peers))
	}
}

func Test_StrangersAreRejected(t *testing.T) {
	victim, err := New(Options{URL: "unused", Advertise: "10.0.0.1:80", Secret: "right"})
	assert.Nil(t, err)
	server := httptest.NewServer(victim.Handler())
	defer server.Close()
	stranger, err := New(Options{URL: server.URL, Advertise: "10.0.0.2:80", Secret: "wrong"})
	assert.Nil(t, err)
	_, err = stranger.Peers(context.Background())
	assert.NotNil(t, err)
	assert.Equal(t, 1, len(victim.snapshot().Members))
}

func Test_OptionsAreValidated(t *testing.T) {
	for _, options := range []Options{
		{Advertise: "a:1", Secret: "s"},
		{URL: "http://lb", Advertise: "a", Secret: "s"},
		{URL: "http://lb", Advertise: ":1", Secret: "s"},
		{URL: "http://lb", Advertise: "a:1"},
	} {
		_, err := New(options)
		assert.NotNil(t, err)
	}
}
