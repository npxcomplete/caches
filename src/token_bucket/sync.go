package token_bucket

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// chunkBytes is the approximate size at which pushes are split.
const chunkBytes = 1 << 20

// peer tracks what one address has been told.
type peer struct {
	address string

	// mut is held for the duration of a push.
	mut  sync.Mutex
	node string
	// self is set once the address turns out to be our own.
	self bool
	// synced is set once the peer holds all our state up to acked.
	synced bool
	acked  uint64
	pushed time.Time
}

// Run keeps the limiter in sync with its peers until the context is done. It
// then pushes the remaining local consumption, for at most the configured
// Timeout, so that it still counts after this node is gone.
func (l *Limiter) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		every(ctx, l.config.DiscoveryInterval, func() {
			_ = l.Discover(ctx)
			l.sweep()
		})
	}()
	every(ctx, l.config.SyncInterval, func() {
		// Not waited for, so that a slow peer does not delay the others.
		for _, p := range l.snapshotPeers() {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if p.mut.TryLock() {
					defer p.mut.Unlock()
					_ = l.push(ctx, p)
				}
			}()
		}
	})
	wg.Wait()
	_ = l.Sync(context.WithoutCancel(ctx))
}

func every(ctx context.Context, interval time.Duration, f func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		f()
		select {
		case <-ticker.C:
		case <-ctx.Done():
		}
	}
}

// Discover updates the set of peers. Run does this periodically.
func (l *Limiter) Discover(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, l.config.Timeout)
	defer cancel()
	addresses, err := l.config.Discovery.Peers(ctx)

	l.peersMut.Lock()
	next := make(map[string]*peer, len(addresses))
	if err != nil {
		// The result is partial, so absence means nothing.
		for address, p := range l.peers {
			next[address] = p
		}
	}
	for _, address := range addresses {
		if known := l.peers[address]; known != nil {
			next[address] = known
		} else {
			next[address] = &peer{address: address}
		}
	}
	l.peers = next
	l.peersMut.Unlock()

	if err != nil {
		err = fmt.Errorf("token_bucket: discovery: %w", err)
		l.config.OnError(err)
	}
	return err
}

// Sync pushes local consumption to all known peers and waits for the result.
// Run does this periodically.
func (l *Limiter) Sync(ctx context.Context) error {
	known := l.snapshotPeers()
	errs := make([]error, len(known))
	var wg sync.WaitGroup
	for i, p := range known {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.mut.Lock()
			defer p.mut.Unlock()
			errs[i] = l.push(ctx, p)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (l *Limiter) snapshotPeers() []*peer {
	l.peersMut.Lock()
	defer l.peersMut.Unlock()
	known := make([]*peer, 0, len(l.peers))
	for _, p := range l.peers {
		known = append(known, p)
	}
	return known
}

// push brings one peer up to date. p.mut must be held.
func (l *Limiter) push(ctx context.Context, p *peer) error {
	if p.self {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, l.config.Timeout)
	defer cancel()
	for {
		states, seq := l.changes(!p.synced, p.acked)
		// Pushing nothing now and then reveals whether the peer restarted.
		if p.synced && len(states) == 0 && l.config.Clock().Sub(p.pushed) < l.config.DiscoveryInterval {
			return nil
		}
		restarted := false
		for first := true; first || len(states) > 0; first = false {
			var chunk []BucketState
			chunk, states = split(states)
			reply, err := l.config.Transport.Push(ctx, p.address, Message{From: l.id, Buckets: chunk})
			if err != nil {
				err = fmt.Errorf("token_bucket: push to %s: %w", p.address, err)
				l.config.OnError(err)
				return err
			}
			if reply.Node == l.id {
				p.self = true
				return nil
			}
			restarted = restarted || (p.node != "" && p.node != reply.Node)
			p.node = reply.Node
		}
		p.pushed = l.config.Clock()
		if p.synced && restarted {
			// The new process only got the latest changes, send everything.
			p.synced = false
			continue
		}
		// If it restarted during a full push, the next push is full again.
		p.synced, p.acked = !restarted, seq
		return nil
	}
}

// changes returns the buckets a peer needs to hear about, and the sequence
// number up to which that is complete. When full is set that is everything we
// know, otherwise it is our own consumption after the given sequence number.
func (l *Limiter) changes(full bool, after uint64) ([]BucketState, uint64) {
	l.mut.Lock()
	defer l.mut.Unlock()
	now := l.config.Clock()
	var states []BucketState
	add := func(key string, b *bucket) {
		b.refill(now, l.config.Rate)
		if b.deficit > 0 {
			states = append(states, b.state(now, key, l.id, full))
		}
	}
	if full {
		for key, b := range l.buckets {
			add(key, b)
		}
		return states, l.seq
	}
	for e := l.recent.Back(); e != nil; e = e.Prev() {
		key := e.Value.(string)
		b := l.buckets[key]
		if b.seq <= after {
			break
		}
		add(key, b)
	}
	return states, l.seq
}

func split(states []BucketState) (chunk, rest []BucketState) {
	size := 0
	for i, state := range states {
		size += 2*len(state.Key) + 150*len(state.Counters) + 64
		if size >= chunkBytes {
			return states[:i+1], states[i+1:]
		}
	}
	return states, nil
}
