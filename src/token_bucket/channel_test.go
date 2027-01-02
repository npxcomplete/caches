package token_bucket

import (
	"context"
	"testing"
	"time"

	"github.com/npxcomplete/handwound"
	"github.com/stretchr/testify/assert"
)

// channelDiscovery finds whichever peers were last sent to it.
type channelDiscovery chan []string

func (d channelDiscovery) Peers(ctx context.Context) ([]string, error) {
	select {
	case found := <-d:
		return found, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type delivery struct {
	message Message
	reply   chan Reply
}

// channelTransport holds the inbox of each host by address.
type channelTransport map[string]chan delivery

func (t channelTransport) Push(ctx context.Context, address string, message Message) (Reply, error) {
	d := delivery{message, make(chan Reply, 1)}
	select {
	case t[address] <- d:
	case <-ctx.Done():
		return Reply{}, ctx.Err()
	}
	select {
	case reply := <-d.reply:
		return reply, nil
	case <-ctx.Done():
		return Reply{}, ctx.Err()
	}
}

func Test_ExhaustingTwoHostsBeforeSyncLeavesNegativeBurst(t *testing.T) {
	// Given two hosts sharing a limit, joined only by simulated discovery and messaging
	const burst = 100
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clock := handwound.NewFixedClock(time.Unix(1e9, 0)) // never advanced, so nothing is refilled

	addresses := []string{"host-1", "host-2"}
	transport := channelTransport{}
	for _, address := range addresses {
		transport[address] = make(chan delivery)
	}
	var hosts []*Limiter
	var discoveries []channelDiscovery
	for _, address := range addresses {
		discovery := make(channelDiscovery, 1)
		host, err := New(Config{
			Rate: 1, Burst: burst, Discovery: discovery, Transport: transport,
			Clock: clock.Now,
		})
		if err != nil {
			t.Fatal(err)
		}
		inbox := transport[address]
		go func() {
			for {
				select {
				case d := <-inbox:
					d.reply <- host.Receive(d.message)
				case <-ctx.Done():
					return
				}
			}
		}()
		hosts = append(hosts, host)
		discoveries = append(discoveries, discovery)
	}

	// When a consumer exhausts one host
	// Then the other, before they sync
	// Then each is empty but not in debt, as neither knows about the other yet
	for _, host := range hosts {
		for i := 0; i < burst; i++ {
			assert.True(t, host.Take("k", 1).Allowed)
		}
		assert.False(t, host.Take("k", 1).Allowed)
		assert.Equal(t, float64(burst), host.buckets["k"].deficit, "empty, but not in debt")
	}

	// When the hosts discover each other and sync
	for i, host := range hosts {
		discoveries[i] <- addresses
		assert.Nil(t, host.Discover(ctx))
	}
	// Then both hold the consumer to a debt of exactly one burst, the amount by which
	// the cluster exceeded its limit. Syncing again does not charge again.
	for round := 0; round < 2; round++ {
		for _, host := range hosts {
			assert.Nil(t, host.Sync(ctx))
		}
		for i, host := range hosts {
			b := host.buckets["k"]
			assert.Equal(t, float64(-burst), host.config.Burst-b.deficit, "internal balance of %s", addresses[i])
			assert.Equal(t, 2, len(b.counters))
			for _, origin := range hosts {
				assert.Equal(t, float64(burst), b.counters[origin.id].total)
			}
			assert.False(t, host.Take("k", 1).Allowed)
		}
	}
}
