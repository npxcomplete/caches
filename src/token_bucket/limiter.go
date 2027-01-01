// Package token_bucket implements a distributed token bucket rate limiter.
//
// Every node decides locally, against its own view of each bucket, and tells
// its peers what it admitted in the background. Taking a token therefore never
// waits for the network and keeps working when peers are unreachable.
//
// The price is that nodes can admit, between syncs, more than the limit in
// total. That excess is not forgiven: a sync applies the full consumption of
// the peers even if it takes the balance negative, and the consumer is then
// denied until the debt has been refilled. Local takes never cause debt.
package token_bucket

import (
	"container/list"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/npxcomplete/caches/src/peers"
)

// Transport delivers messages to peers.
type Transport interface {
	// Push delivers the message to Limiter.Receive of the node at address, and
	// returns its reply.
	Push(ctx context.Context, address string, message Message) (Reply, error)
}

// Config configures New. All nodes must use the same Rate and Burst.
type Config struct {
	// Rate is the number of tokens added to each bucket per second, across the
	// whole cluster.
	Rate float64
	// Burst is the capacity of each bucket, and its initial balance.
	Burst float64

	// Discovery finds the other nodes.
	Discovery peers.Discoverer
	// Transport reaches them, see HTTP.
	Transport Transport

	// SyncInterval is the time between pushes of local consumption to peers.
	// Shorter intervals reduce over-admission. Defaults to 100ms.
	SyncInterval time.Duration
	// DiscoveryInterval is the time between searches for peers. Defaults to
	// 30s.
	DiscoveryInterval time.Duration
	// Timeout bounds each push and each discovery. Defaults to 5s.
	Timeout time.Duration

	// OnError is told about failed discoveries and pushes. They are always
	// retried, so this is for logs and metrics. It may be called concurrently.
	OnError func(error)
	// Clock defaults to time.Now.
	Clock func() time.Time
}

// Decision is the outcome of a Take.
type Decision struct {
	Allowed bool
	// Balance remaining after the decision, negative when in debt.
	Balance float64
	// RetryAfter is how long until the same request would be allowed if nobody
	// else takes tokens. It is zero when allowed, and negative if the request
	// can never be allowed.
	RetryAfter time.Duration
}

// Message shares one node's consumption with another.
type Message struct {
	From    string        `json:"from"`
	Buckets []BucketState `json:"buckets,omitempty"`
}

// BucketState is the sender's view of one bucket.
type BucketState struct {
	// Key is binary so that keys which are not valid UTF-8 survive JSON.
	Key      []byte         `json:"key"`
	Deficit  float64        `json:"deficit"`
	Counters []CounterState `json:"counters"`
}

// CounterState is the total one node has admitted in one epoch.
type CounterState struct {
	Node      string  `json:"node"`
	Epoch     int64   `json:"epoch"`
	Total     float64 `json:"total"`
	AgeMillis int64   `json:"age_ms"`
}

// Reply acknowledges a Message.
type Reply struct {
	// Node identifies the receiver, so that senders can recognise themselves
	// and peers that have restarted.
	Node string `json:"node"`
}

// Limiter is one node of a distributed rate limiter. It is safe for concurrent
// use.
type Limiter struct {
	config Config
	// id is unique to this process, a restarted node is a new node.
	id string

	mut       sync.Mutex
	buckets   map[string]*bucket
	recent    *list.List // keys by seq, latest last
	seq       uint64
	lastEpoch int64

	peersMut sync.Mutex
	peers    map[string]*peer
}

// New returns a limiter which only limits locally until Run is called.
func New(config Config) (*Limiter, error) {
	if !(config.Rate > 0) || math.IsInf(config.Rate, 0) {
		return nil, fmt.Errorf("token_bucket: Rate must be positive and finite, got %v", config.Rate)
	}
	if !(config.Burst > 0) || math.IsInf(config.Burst, 0) {
		return nil, fmt.Errorf("token_bucket: Burst must be positive and finite, got %v", config.Burst)
	}
	if config.Discovery == nil || config.Transport == nil {
		return nil, errors.New("token_bucket: Discovery and Transport are required")
	}
	if config.SyncInterval <= 0 {
		config.SyncInterval = 100 * time.Millisecond
	}
	if config.DiscoveryInterval <= 0 {
		config.DiscoveryInterval = 30 * time.Second
	}
	if config.Timeout <= 0 {
		config.Timeout = 5 * time.Second
	}
	if config.OnError == nil {
		config.OnError = func(error) {}
	}
	if config.Clock == nil {
		config.Clock = time.Now
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	return &Limiter{
		config:  config,
		id:      hex.EncodeToString(id[:]),
		buckets: map[string]*bucket{},
		recent:  list.New(),
		peers:   map[string]*peer{},
	}, nil
}

// Take removes n tokens from the bucket of key if it holds that many.
// Requests that are negative, NaN or above the burst are never allowed.
func (l *Limiter) Take(key string, n float64) Decision {
	l.mut.Lock()
	defer l.mut.Unlock()
	now := l.config.Clock()
	b := l.buckets[key]
	deficit := 0.0
	if b != nil {
		b.refill(now, l.config.Rate)
		deficit = b.deficit
	}
	balance := l.config.Burst - deficit
	if !(n >= 0 && n <= l.config.Burst) {
		return Decision{Balance: balance, RetryAfter: -1}
	}
	if n > balance {
		return Decision{Balance: balance, RetryAfter: l.timeToRefill(n - balance)}
	}
	if n == 0 {
		return Decision{Allowed: true, Balance: balance}
	}

	if b == nil {
		b = &bucket{refilled: now, counters: map[string]counter{}}
		l.buckets[key] = b
	}
	own, ok := b.counters[l.id]
	if !ok || b.deficit == 0 || now.Sub(own.advanced) > counterTTL/2 {
		// Everything before this has been refilled or is long since shared.
		l.lastEpoch = max(l.lastEpoch+1, now.UnixNano())
		own = counter{epoch: l.lastEpoch}
	}
	own.total += n
	own.advanced = now
	b.counters[l.id] = own
	b.deficit += n

	l.seq++
	b.seq = l.seq
	if b.recent == nil {
		b.recent = l.recent.PushBack(key)
	} else {
		l.recent.MoveToBack(b.recent)
	}
	return Decision{Allowed: true, Balance: balance - n}
}

// Balance returns the tokens available to key, negative when in debt.
func (l *Limiter) Balance(key string) float64 {
	return l.Take(key, 0).Balance
}

func (l *Limiter) timeToRefill(tokens float64) time.Duration {
	// Rounded up, such that waiting exactly this long is enough.
	nanos := math.Ceil(tokens/l.config.Rate*float64(time.Second)) + 1
	if nanos >= math.MaxInt64 {
		return math.MaxInt64
	}
	return time.Duration(nanos)
}

// Receive applies the consumption reported by a peer. It is called by the
// receiving side of a Transport.
func (l *Limiter) Receive(message Message) Reply {
	reply := Reply{Node: l.id}
	if message.From == l.id {
		return reply
	}
	l.mut.Lock()
	defer l.mut.Unlock()
	now := l.config.Clock()
	for _, state := range message.Buckets {
		b := l.buckets[string(state.Key)]
		if b == nil {
			if !(state.Deficit > 0) {
				continue // full, which is what a missing bucket means
			}
			b = &bucket{refilled: now, counters: map[string]counter{}}
			l.buckets[string(state.Key)] = b
		}
		b.refill(now, l.config.Rate)
		b.merge(now, l.id, state)
	}
	return reply
}

// sweep forgets full buckets, which are equivalent to missing ones, and the
// counters of nodes that are long gone.
func (l *Limiter) sweep() {
	l.mut.Lock()
	defer l.mut.Unlock()
	now := l.config.Clock()
	visited := 0
	for key, b := range l.buckets {
		b.refill(now, l.config.Rate)
		if b.deficit == 0 {
			if b.recent != nil {
				l.recent.Remove(b.recent)
			}
			delete(l.buckets, key)
		} else {
			for node, c := range b.counters {
				if now.Sub(c.advanced) > counterTTL {
					delete(b.counters, node)
				}
			}
		}
		// Let takes through regularly. Changing a map while ranging over it is
		// well defined, and access is still serialised by the mutex.
		if visited++; visited%1000 == 0 {
			l.mut.Unlock()
			l.mut.Lock()
			now = l.config.Clock()
		}
	}
}
