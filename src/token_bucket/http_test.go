package token_bucket

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/npxcomplete/caches/src/peers"
	"github.com/stretchr/testify/assert"
)

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for: " + what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Real nodes, over real sockets, that run concurrently.
func Test_RunOverHTTP(t *testing.T) {
	transport, err := NewHTTP(HTTPOptions{Secret: "s3cret"})
	assert.Nil(t, err)

	var muxes []*http.ServeMux
	var addresses peers.Static
	for i := 0; i < 3; i++ {
		mux := http.NewServeMux()
		server := httptest.NewServer(mux)
		defer server.Close()
		muxes = append(muxes, mux)
		addresses = append(addresses, strings.TrimPrefix(server.URL, "http://"))
	}
	// A dead peer must not get in the way.
	addresses = append(addresses, "127.0.0.1:1")

	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	var nodes []*Limiter
	for _, mux := range muxes {
		l, err := New(Config{
			Rate: 0.001, Burst: 100, Discovery: addresses, Transport: transport,
			SyncInterval: 5 * time.Millisecond,
		})
		assert.Nil(t, err)
		mux.Handle(DefaultPath, transport.Handler(l))
		nodes = append(nodes, l)
	}
	key := "not utf8: \xff\xfe"
	for _, l := range nodes {
		assert.True(t, l.Take(key, 100).Allowed)
	}
	for _, l := range nodes {
		running.Add(1)
		go func() {
			defer running.Done()
			l.Run(ctx)
		}()
	}
	for _, l := range nodes {
		eventually(t, "debt from both peers", func() bool { return l.Balance(key) < -199 })
		assert.InDelta(t, -200, l.Balance(key), 0.1)
	}
	cancel()
	running.Wait()
}

func Test_HandlerRejectsStrangers(t *testing.T) {
	good, _ := NewHTTP(HTTPOptions{Secret: "right"})
	bad, _ := NewHTTP(HTTPOptions{Secret: "wrong"})
	l, err := New(Config{Rate: 1, Burst: 10, Discovery: peers.Static{}, Transport: good})
	assert.Nil(t, err)
	mux := http.NewServeMux()
	mux.Handle(DefaultPath, good.Handler(l))
	server := httptest.NewServer(mux)
	defer server.Close()
	address := strings.TrimPrefix(server.URL, "http://")
	message := Message{From: "x", Buckets: []BucketState{{
		Key: []byte("k"), Deficit: 5, Counters: []CounterState{{Node: "x", Epoch: 1, Total: 5}},
	}}}

	_, err = bad.Push(context.Background(), address, message)
	assert.NotNil(t, err)
	assert.Equal(t, 10.0, l.Balance("k"))
	_, err = good.Push(context.Background(), address, message)
	assert.Nil(t, err)
	assert.InDelta(t, 5, l.Balance("k"), 0.5)

	_, err = NewHTTP(HTTPOptions{})
	assert.NotNil(t, err)
}
