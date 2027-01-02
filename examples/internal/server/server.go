// Package server is the part that the example commands have in common: an HTTP
// server whose /healthz endpoint is rate limited across all of its peers.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/npxcomplete/caches/src/peers"
	"github.com/npxcomplete/caches/src/token_bucket"
)

// Options are the settings that every example accepts.
type Options struct {
	Port   int
	Rate   float64
	Burst  float64
	Secret string
}

// ParseFlags registers the common flags, next to those the caller already
// registered, and parses the command line.
func ParseFlags() Options {
	var o Options
	flag.IntVar(&o.Port, "port", 8080, "port to listen on, and on which peers are reached")
	flag.Float64Var(&o.Rate, "rate", 5, "requests per second allowed per client, across all peers")
	flag.Float64Var(&o.Burst, "burst", 20, "requests a client may burst to")
	flag.Parse()
	// Not a flag, as those are visible to other users of the machine.
	if o.Secret = os.Getenv("PEER_SECRET"); o.Secret == "" {
		log.Fatal("PEER_SECRET must be set, to the same value for all peers")
	}
	return o
}

// Run serves until the process is asked to stop. The mux may already hold
// handlers that the discovery method needs.
func Run(o Options, discovery peers.Discoverer, mux *http.ServeMux) error {
	transport, err := token_bucket.NewHTTP(token_bucket.HTTPOptions{Secret: o.Secret})
	if err != nil {
		return err
	}
	limiter, err := token_bucket.New(token_bucket.Config{
		Rate:      o.Rate,
		Burst:     o.Burst,
		Discovery: &logged{Discoverer: discovery},
		Transport: transport,
		// Short, so that the examples find each other quickly.
		DiscoveryInterval: 5 * time.Second,
		OnError:           (&throttledLog{}).print,
	})
	if err != nil {
		return err
	}
	mux.Handle(token_bucket.DefaultPath, transport.Handler(limiter))
	mux.Handle("/healthz", healthz(limiter))

	listener, err := net.Listen("tcp", fmt.Sprintf(":%d", o.Port))
	if err != nil {
		return err
	}
	log.Printf("listening on %s", listener.Addr())
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(listener) }()

	syncing, stopSyncing := context.WithCancel(context.Background())
	synced := make(chan struct{})
	go func() {
		defer close(synced)
		limiter.Run(syncing)
	}()

	signals, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	select {
	case err = <-served:
	case <-signals.Done():
		timeout, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = srv.Shutdown(timeout)
	}
	// Only once requests have stopped, so that the last ones are shared too.
	stopSyncing()
	<-synced
	return err
}

// healthz spends one token of the calling client per request. Clients are told
// apart by address, which keeps a noisy client from failing the health checks
// of others. Behind a proxy all clients share its address, so a real service
// should exempt its health check or limit by something like an API key.
func healthz(limiter *token_bucket.Limiter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			client = r.RemoteAddr
		}
		decision := limiter.Take(client, 1)
		status, code := "ok", http.StatusOK
		if !decision.Allowed {
			status, code = "rate limited", http.StatusTooManyRequests
			if decision.RetryAfter > 0 {
				w.Header().Set("Retry-After", fmt.Sprint(math.Ceil(decision.RetryAfter.Seconds())))
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": status, "balance": decision.Balance})
	})
}

// logged reports changes in the discovered peers.
type logged struct {
	peers.Discoverer
	last []string
}

func (l *logged) Peers(ctx context.Context) ([]string, error) {
	found, err := l.Discoverer.Peers(ctx)
	sorted := slices.Sorted(slices.Values(found))
	if err == nil && !slices.Equal(sorted, l.last) {
		log.Printf("peers: %s", strings.Join(sorted, ", "))
		l.last = sorted
	}
	return found, err
}

// throttledLog prints at most one error per second, since an unreachable peer
// fails on every sync.
type throttledLog struct {
	mut  sync.Mutex
	last time.Time
}

func (t *throttledLog) print(err error) {
	t.mut.Lock()
	defer t.mut.Unlock()
	if !errors.Is(err, context.Canceled) && time.Since(t.last) > time.Second {
		t.last = time.Now()
		log.Print(err)
	}
}
