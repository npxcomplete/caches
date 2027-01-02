package token_bucket

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/npxcomplete/caches/src/peers"
	"github.com/npxcomplete/handwound"
	"github.com/stretchr/testify/assert"
)

// cluster is a set of limiters with a shared fake clock and network.
type cluster struct {
	t      *testing.T
	config Config
	clock  *handwound.FixedClock

	mut   sync.Mutex
	nodes map[string]*Limiter
	down  map[string]bool
	sent  int // buckets
}

func newCluster(t *testing.T, rate, burst float64, names ...string) *cluster {
	c := &cluster{t: t, clock: handwound.NewFixedClock(time.Unix(1e9, 0)), nodes: map[string]*Limiter{}, down: map[string]bool{}}
	c.config = Config{Rate: rate, Burst: burst, Discovery: c, Transport: c, Clock: c.clock.Now}
	for _, name := range names {
		c.start(name)
	}
	return c
}

func (c *cluster) start(name string) *Limiter {
	l, err := New(c.config)
	assert.Nil(c.t, err)
	c.mut.Lock()
	c.nodes[name] = l
	c.mut.Unlock()
	return l
}

func (c *cluster) Peers(context.Context) ([]string, error) {
	c.mut.Lock()
	defer c.mut.Unlock()
	var names []string
	for name := range c.nodes {
		names = append(names, name)
	}
	return names, nil
}

func (c *cluster) Push(_ context.Context, address string, m Message) (Reply, error) {
	c.mut.Lock()
	node, down := c.nodes[address], c.down[address]
	c.sent += len(m.Buckets)
	c.mut.Unlock()
	if down || node == nil {
		return Reply{}, errors.New("unreachable")
	}
	return node.Receive(m), nil
}

func (c *cluster) sync(names ...string) {
	for _, name := range names {
		assert.Nil(c.t, c.nodes[name].Discover(context.Background()))
		_ = c.nodes[name].Sync(context.Background())
	}
}

func (c *cluster) assertBalance(want float64, names ...string) {
	c.t.Helper()
	for _, name := range names {
		assert.InDelta(c.t, want, c.nodes[name].Balance("k"), 1e-6, name)
	}
}

func Test_TakeAndRefill(t *testing.T) {
	// Given a consumer with a full bucket on a single host
	c := newCluster(t, 10, 100, "a")
	a := c.nodes["a"]

	// When it asks for more than it has left
	assert.Equal(t, Decision{Allowed: true, Balance: 30}, a.Take("k", 70))
	denied := a.Take("k", 40)
	// Then it is refused at no cost, and told how long to wait
	assert.False(t, denied.Allowed)
	assert.Equal(t, 30.0, denied.Balance, "a denied request must not consume")
	assert.InDelta(t, 1.0, denied.RetryAfter.Seconds(), 1e-6)

	// When it waits that long
	// Then the same request succeeds, as tokens return at the configured rate
	c.clock.Advance(denied.RetryAfter)
	assert.True(t, a.Take("k", 40).Allowed, "RetryAfter must be sufficient")
	// When it stays idle for far longer than a refill takes
	// Then it can save up no more than the burst
	c.clock.Advance(time.Hour)
	c.assertBalance(100, "a")
}

func Test_ImpossibleRequests(t *testing.T) {
	// Given a consumer with a full bucket
	c := newCluster(t, 10, 100, "a")
	// When it asks for an amount that no bucket could ever supply
	// Then it is refused and told that waiting will not help
	for _, n := range []float64{-1, 101, math.NaN(), math.Inf(1), math.Inf(-1)} {
		got := c.nodes["a"].Take("k", n)
		assert.False(t, got.Allowed)
		assert.True(t, got.RetryAfter < 0)
	}
	// Then malformed requests can neither spend nor mint tokens
	c.assertBalance(100, "a")
}

func Test_SyncTakesConsumerNegative(t *testing.T) {
	// Given a cluster in which each host is unaware of what the others admit
	c := newCluster(t, 10, 100, "a", "b", "c")
	// When a consumer spends its entire burst on every host
	// Then each host stops at empty, since local decisions never create debt
	for _, l := range c.nodes {
		assert.True(t, l.Take("k", 100).Allowed)
		assert.False(t, l.Take("k", 1).Allowed, "local takes must not cause debt")
	}
	// When the hosts share their consumption
	// Then all agree that the excess is owed, as the limit is for the cluster
	c.sync("a", "b", "c")
	c.assertBalance(-200, "a", "b", "c")

	// Then the consumer is refused on every host until the debt is repaid
	got := c.nodes["a"].Take("k", 1)
	assert.False(t, got.Allowed)
	assert.InDelta(t, 20.1, got.RetryAfter.Seconds(), 1e-6)

	// When only the debt has been refilled
	// Then the consumer is still refused
	c.clock.Advance(20 * time.Second)
	assert.False(t, c.nodes["b"].Take("k", 1).Allowed)
	// When there are tokens beyond the debt
	// Then the consumer is served again
	c.clock.Advance(time.Second)
	assert.True(t, c.nodes["b"].Take("k", 1).Allowed)
}

func Test_MessagesMayRepeatAndReorder(t *testing.T) {
	// Given two reports of consumption, the later of which includes the earlier
	c := newCluster(t, 1, 100, "a", "b")
	a, b := c.nodes["a"], c.nodes["b"]
	a.Take("k", 10)
	first, _ := a.changes(false, 0)
	a.Take("k", 20)
	second, _ := a.changes(false, 0)

	// When an unreliable network delivers them out of order, and twice
	for _, states := range [][]BucketState{second, first, second, first} {
		b.Receive(Message{From: a.id, Buckets: states})
	}
	// Then every token is charged exactly once
	c.assertBalance(70, "b")
}

func Test_OnlyChangesArePushed(t *testing.T) {
	// Given a peer that is up to date on many consumers
	c := newCluster(t, 1, 100, "a", "b")
	for i := 0; i < 50; i++ {
		c.nodes["a"].Take(fmt.Sprint(i), 10)
	}
	c.sync("a")
	// When nothing was consumed since
	// Then syncing sends no consumers
	c.sent = 0
	c.sync("a")
	assert.Equal(t, 0, c.sent)
	// When one consumer is active
	// Then only that one is sent, which keeps the cost of a sync proportional to
	// activity rather than to the number of consumers
	c.nodes["a"].Take("7", 10)
	c.sync("a")
	assert.Equal(t, 1, c.sent)
}

func Test_FailedPushIsRetried(t *testing.T) {
	// Given two hosts that know each other
	c := newCluster(t, 1, 100, "a", "b")
	c.sync("a")
	// When consumption happens while the peer is unreachable
	c.down["b"] = true
	c.nodes["a"].Take("k", 10)
	c.sync("a")
	// Then the peer does not hear of it
	c.assertBalance(100, "b")
	// When the peer is reachable again
	// Then it catches up, so an outage delays consumption but never loses it
	c.down["b"] = false
	c.sync("a")
	c.assertBalance(90, "b")
}

func Test_JoiningNodeLearnsBalanceNotHistory(t *testing.T) {
	// Given a cluster where a consumer has long been active, so that the total it
	// ever consumed is far more than it currently owes
	c := newCluster(t, 10, 100, "a", "b")
	c.nodes["a"].Take("k", 100)
	c.nodes["b"].Take("k", 100)
	c.sync("a", "b")
	for i := 0; i < 100; i++ {
		c.clock.Advance(11 * time.Second)
		assert.True(t, c.nodes["a"].Take("k", 10).Allowed)
		c.clock.Advance(time.Second)
		assert.True(t, c.nodes["b"].Take("k", 110).RetryAfter < 0)
		c.sync("a", "b")
	}
	want := c.nodes["a"].Balance("k")
	c.nodes["a"].Take("k", 50)
	c.nodes["b"].Take("k", 50)
	c.sync("a", "b")
	// When a new host joins, as happens when scaling out
	c.start("c")
	c.sync("a", "b")
	// Then it adopts the current balance, and does not charge for history that
	// was refilled before it existed
	c.assertBalance(want-100, "a", "b", "c")
}

func Test_RestartedNodeIsToldEverything(t *testing.T) {
	// Given two hosts that agree a consumer is in debt
	c := newCluster(t, 1, 100, "a", "b")
	c.nodes["a"].Take("k", 40)
	c.nodes["b"].Take("k", 80)
	c.sync("a", "b")
	c.assertBalance(-20, "a", "b")

	// When one of them restarts at the same address and loses its state
	c.start("b") // same address, empty state
	c.nodes["a"].Take("other", 1)
	c.sync("a")
	// Then it is told of the debt again, so a restart is no way to escape it
	c.assertBalance(-20, "a", "b")

	// When it restarts while no consumer is active
	c.start("b")
	c.clock.Advance(30 * time.Second)
	c.sync("a")
	// Then the restart is still noticed, and the balance restored
	c.assertBalance(10, "a", "b")
}

func Test_HealedPartitionDoesNotChargeRefilledConsumption(t *testing.T) {
	// Given two hosts that are cut off from each other
	c := newCluster(t, 10, 100, "a", "b")
	c.sync("a", "b")
	c.down["a"], c.down["b"] = true, true
	// When a consumer stays within the limit on one of them for an hour
	c.nodes["a"].Take("k", 100)
	c.nodes["b"].Take("k", 100)
	for i := 0; i < 360; i++ {
		c.clock.Advance(10 * time.Second)
		assert.True(t, c.nodes["a"].Take("k", 100).Allowed)
	}
	// When the partition heals
	c.down["a"], c.down["b"] = false, false
	c.sync("a", "b")
	// Then only what is still owed is charged. Charging for the entire hour would
	// lock out a consumer that did nothing wrong.
	c.assertBalance(0, "a", "b")
}

func Test_IdleStateIsForgotten(t *testing.T) {
	// Given many consumers that were each active once
	c := newCluster(t, 10, 100, "a", "b")
	for i := 0; i < 2500; i++ {
		c.nodes["a"].Take(fmt.Sprint(i), 10)
	}
	c.sync("a")
	assert.Equal(t, 2500, len(c.nodes["b"].buckets))
	// When all are refilled, except for one that is still active
	c.clock.Advance(time.Second)
	c.nodes["a"].Take("k", 10)
	for _, l := range c.nodes {
		l.sweep()
	}
	// Then only the active one takes up memory, as the number of consumers that
	// ever existed is unbounded
	assert.Equal(t, 1, len(c.nodes["a"].buckets))
	assert.Equal(t, 1, c.nodes["a"].recent.Len())
	assert.Equal(t, 0, len(c.nodes["b"].buckets))
	// When a forgotten consumer returns
	// Then its new consumption is still shared correctly
	c.nodes["a"].Take("3", 10)
	c.sync("a")
	assert.InDelta(t, 90, c.nodes["b"].Balance("3"), 1e-6)
}

func Test_ClusterHoldsRateUnderOverload(t *testing.T) {
	// Given a cluster in which demand on every host exceeds the limit by itself
	const rate, burst, seconds = 100.0, 50.0, 300
	names := []string{"a", "b", "c", "d", "e"}
	c := newCluster(t, rate, burst, names...)
	rng := rand.New(rand.NewSource(1))
	total := 0.0
	late := 0.0
	// When the overload is sustained while hosts sync periodically
	for tick := 0; tick < seconds*100; tick++ {
		c.clock.Advance(10 * time.Millisecond)
		for _, name := range names {
			n := float64(1 + rng.Intn(5))
			if c.nodes[name].Take("k", n).Allowed {
				total += n
				if tick >= seconds*50 {
					late += n
				}
			}
		}
		if tick%10 == 0 {
			c.sync(names...)
		}
	}
	// Then the cluster as a whole admits the configured rate, regardless of its
	// size, as over-admission between syncs is repaid
	t.Logf("admitted %.1f/s overall, %.1f/s in the second half", total/seconds, late/(seconds/2))
	assert.InDelta(t, rate, late/(seconds/2), rate*0.05)
	assert.True(t, total <= rate*seconds*1.05+burst*float64(len(names)))
}

func Test_RunSharesRemainingConsumptionOnShutdown(t *testing.T) {
	// Given a host with consumption that its peer has not heard of
	c := newCluster(t, 1, 100, "a", "b")
	c.sync("a")
	c.nodes["a"].Take("k", 30)
	// When the host is shut down
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.nodes["a"].Run(ctx)
	// Then the consumption outlives it, so deployments do not hand out free tokens
	c.assertBalance(70, "b")
}

type failingDiscovery struct{ fail bool }

func (d *failingDiscovery) Peers(context.Context) ([]string, error) {
	if d.fail {
		return []string{"new"}, errors.New("partial")
	}
	return []string{"old"}, nil
}

func Test_FailedDiscoveryKeepsKnownPeers(t *testing.T) {
	// Given a host that has discovered a peer
	c := newCluster(t, 1, 1)
	discovery := &failingDiscovery{}
	reported := 0
	c.config.Discovery = discovery
	c.config.OnError = func(error) { reported++ }
	l := c.start("a")
	assert.Nil(t, l.Discover(context.Background()))
	// When discovery fails having found only some of the peers
	discovery.fail = true
	assert.NotNil(t, l.Discover(context.Background()))
	// Then the failure is reported, new peers are used and known ones are kept,
	// so an outage of the discovery service does not stop hosts from syncing
	assert.Equal(t, 2, len(l.peers))
	assert.Equal(t, 1, reported)
	// When discovery recovers
	// Then peers that are really gone are dropped
	discovery.fail = false
	assert.Nil(t, l.Discover(context.Background()))
	assert.Equal(t, 1, len(l.peers))
}

func Test_ConfigIsValidated(t *testing.T) {
	// Given a valid configuration
	c := newCluster(t, 1, 1)
	// When any required setting is missing or makes no sense
	for _, breakIt := range []func(*Config){
		func(c *Config) { c.Rate = 0 },
		func(c *Config) { c.Rate = math.NaN() },
		func(c *Config) { c.Burst = math.Inf(1) },
		func(c *Config) { c.Discovery = nil },
		func(c *Config) { c.Transport = nil },
	} {
		config := c.config
		breakIt(&config)
		_, err := New(config)
		// Then it is rejected at startup, rather than limit incorrectly later
		assert.NotNil(t, err)
	}
}

func Benchmark_Take_parallel(b *testing.B) {
	l, _ := New(Config{Rate: 1e9, Burst: 1e9, Discovery: peers.Static{}, Transport: &HTTP{}})
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			l.Take("k", 1)
		}
	})
}
