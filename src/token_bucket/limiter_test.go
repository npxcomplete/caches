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
	"github.com/stretchr/testify/assert"
)

// cluster is a set of limiters with a shared fake clock and network.
type cluster struct {
	t      *testing.T
	config Config

	mut   sync.Mutex
	now   time.Time
	nodes map[string]*Limiter
	down  map[string]bool
	sent  int // buckets
}

func newCluster(t *testing.T, rate, burst float64, names ...string) *cluster {
	c := &cluster{t: t, now: time.Unix(1e9, 0), nodes: map[string]*Limiter{}, down: map[string]bool{}}
	c.config = Config{Rate: rate, Burst: burst, Discovery: c, Transport: c, Clock: c.clock}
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

func (c *cluster) clock() time.Time {
	c.mut.Lock()
	defer c.mut.Unlock()
	return c.now
}

func (c *cluster) advance(d time.Duration) {
	c.mut.Lock()
	defer c.mut.Unlock()
	c.now = c.now.Add(d)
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
	c := newCluster(t, 10, 100, "a")
	a := c.nodes["a"]

	assert.Equal(t, Decision{Allowed: true, Balance: 30}, a.Take("k", 70))
	denied := a.Take("k", 40)
	assert.False(t, denied.Allowed)
	assert.Equal(t, 30.0, denied.Balance, "a denied request must not consume")
	assert.InDelta(t, 1.0, denied.RetryAfter.Seconds(), 1e-6)

	c.advance(denied.RetryAfter)
	assert.True(t, a.Take("k", 40).Allowed, "RetryAfter must be sufficient")
	c.advance(time.Hour)
	c.assertBalance(100, "a")
}

func Test_ImpossibleRequests(t *testing.T) {
	c := newCluster(t, 10, 100, "a")
	for _, n := range []float64{-1, 101, math.NaN(), math.Inf(1), math.Inf(-1)} {
		got := c.nodes["a"].Take("k", n)
		assert.False(t, got.Allowed)
		assert.True(t, got.RetryAfter < 0)
	}
	c.assertBalance(100, "a")
}

func Test_SyncTakesConsumerNegative(t *testing.T) {
	c := newCluster(t, 10, 100, "a", "b", "c")
	for _, l := range c.nodes {
		assert.True(t, l.Take("k", 100).Allowed)
		assert.False(t, l.Take("k", 1).Allowed, "local takes must not cause debt")
	}
	c.sync("a", "b", "c")
	c.assertBalance(-200, "a", "b", "c")

	got := c.nodes["a"].Take("k", 1)
	assert.False(t, got.Allowed)
	assert.InDelta(t, 20.1, got.RetryAfter.Seconds(), 1e-6)

	c.advance(20 * time.Second)
	assert.False(t, c.nodes["b"].Take("k", 1).Allowed)
	c.advance(time.Second)
	assert.True(t, c.nodes["b"].Take("k", 1).Allowed)
}

func Test_MessagesMayRepeatAndReorder(t *testing.T) {
	c := newCluster(t, 1, 100, "a", "b")
	a, b := c.nodes["a"], c.nodes["b"]
	a.Take("k", 10)
	first, _ := a.changes(false, 0)
	a.Take("k", 20)
	second, _ := a.changes(false, 0)

	for _, states := range [][]BucketState{second, first, second, first} {
		b.Receive(Message{From: a.id, Buckets: states})
	}
	c.assertBalance(70, "b")
}

func Test_OnlyChangesArePushed(t *testing.T) {
	c := newCluster(t, 1, 100, "a", "b")
	for i := 0; i < 50; i++ {
		c.nodes["a"].Take(fmt.Sprint(i), 10)
	}
	c.sync("a")
	c.sent = 0
	c.sync("a")
	assert.Equal(t, 0, c.sent)
	c.nodes["a"].Take("7", 10)
	c.sync("a")
	assert.Equal(t, 1, c.sent)
}

func Test_FailedPushIsRetried(t *testing.T) {
	c := newCluster(t, 1, 100, "a", "b")
	c.sync("a")
	c.down["b"] = true
	c.nodes["a"].Take("k", 10)
	c.sync("a")
	c.assertBalance(100, "b")
	c.down["b"] = false
	c.sync("a")
	c.assertBalance(90, "b")
}

func Test_JoiningNodeLearnsBalanceNotHistory(t *testing.T) {
	c := newCluster(t, 10, 100, "a", "b")
	c.nodes["a"].Take("k", 100)
	c.nodes["b"].Take("k", 100)
	c.sync("a", "b")
	// Consume for a while without the bucket ever being full.
	for i := 0; i < 100; i++ {
		c.advance(11 * time.Second)
		assert.True(t, c.nodes["a"].Take("k", 10).Allowed)
		c.advance(time.Second)
		assert.True(t, c.nodes["b"].Take("k", 110).RetryAfter < 0)
		c.sync("a", "b")
	}
	want := c.nodes["a"].Balance("k")
	c.nodes["a"].Take("k", 50)
	c.nodes["b"].Take("k", 50)
	c.sync("a", "b")
	c.start("c")
	c.sync("a", "b")
	c.assertBalance(want-100, "a", "b", "c")
}

func Test_RestartedNodeIsToldEverything(t *testing.T) {
	c := newCluster(t, 1, 100, "a", "b")
	c.nodes["a"].Take("k", 40)
	c.nodes["b"].Take("k", 80)
	c.sync("a", "b")
	c.assertBalance(-20, "a", "b")

	c.start("b") // same address, empty state
	c.nodes["a"].Take("other", 1)
	c.sync("a")
	c.assertBalance(-20, "a", "b")

	// Also without any new consumption, once the heartbeat is due.
	c.start("b")
	c.advance(30 * time.Second)
	c.sync("a")
	c.assertBalance(10, "a", "b")
}

func Test_HealedPartitionDoesNotChargeRefilledConsumption(t *testing.T) {
	c := newCluster(t, 10, 100, "a", "b")
	c.sync("a", "b")
	c.down["a"], c.down["b"] = true, true
	c.nodes["a"].Take("k", 100)
	c.nodes["b"].Take("k", 100)
	for i := 0; i < 360; i++ {
		c.advance(10 * time.Second)
		assert.True(t, c.nodes["a"].Take("k", 100).Allowed)
	}
	c.down["a"], c.down["b"] = false, false
	c.sync("a", "b")
	// 36000 tokens were missed, but all except the last 100 were refilled.
	c.assertBalance(0, "a", "b")
}

func Test_IdleStateIsForgotten(t *testing.T) {
	c := newCluster(t, 10, 100, "a", "b")
	for i := 0; i < 2500; i++ {
		c.nodes["a"].Take(fmt.Sprint(i), 10)
	}
	c.sync("a")
	assert.Equal(t, 2500, len(c.nodes["b"].buckets))
	c.advance(time.Second)
	c.nodes["a"].Take("k", 10)
	for _, l := range c.nodes {
		l.sweep()
	}
	assert.Equal(t, 1, len(c.nodes["a"].buckets))
	assert.Equal(t, 1, c.nodes["a"].recent.Len())
	assert.Equal(t, 0, len(c.nodes["b"].buckets))
	// New consumption is recognised despite the forgotten counters.
	c.nodes["a"].Take("3", 10)
	c.sync("a")
	assert.InDelta(t, 90, c.nodes["b"].Balance("3"), 1e-6)
}

// Under sustained overload the cluster as a whole must be held to the rate.
func Test_ClusterHoldsRateUnderOverload(t *testing.T) {
	const rate, burst, seconds = 100.0, 50.0, 300
	names := []string{"a", "b", "c", "d", "e"}
	c := newCluster(t, rate, burst, names...)
	rng := rand.New(rand.NewSource(1))
	total := 0.0
	late := 0.0
	for tick := 0; tick < seconds*100; tick++ {
		c.advance(10 * time.Millisecond)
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
	t.Logf("admitted %.1f/s overall, %.1f/s in the second half", total/seconds, late/(seconds/2))
	assert.InDelta(t, rate, late/(seconds/2), rate*0.05)
	assert.True(t, total <= rate*seconds*1.05+burst*float64(len(names)))
}

func Test_RunSharesRemainingConsumptionOnShutdown(t *testing.T) {
	c := newCluster(t, 1, 100, "a", "b")
	c.sync("a")
	c.nodes["a"].Take("k", 30)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.nodes["a"].Run(ctx)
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
	c := newCluster(t, 1, 1)
	discovery := &failingDiscovery{}
	reported := 0
	c.config.Discovery = discovery
	c.config.OnError = func(error) { reported++ }
	l := c.start("a")
	assert.Nil(t, l.Discover(context.Background()))
	discovery.fail = true
	assert.NotNil(t, l.Discover(context.Background()))
	assert.Equal(t, 2, len(l.peers))
	assert.Equal(t, 1, reported)
	discovery.fail = false
	assert.Nil(t, l.Discover(context.Background()))
	assert.Equal(t, 1, len(l.peers))
}

func Test_ConfigIsValidated(t *testing.T) {
	c := newCluster(t, 1, 1)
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
