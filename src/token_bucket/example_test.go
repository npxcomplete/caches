package token_bucket_test

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"

	"github.com/npxcomplete/caches/src/peers"
	"github.com/npxcomplete/caches/src/peers/kubernetes"
	"github.com/npxcomplete/caches/src/peers/load_balancer"
	"github.com/npxcomplete/caches/src/token_bucket"
)

// Limits each customer to 100 requests per second across a deployment, part of
// which runs in Kubernetes and part behind a load balancer.
func Example() {
	secret := os.Getenv("PEER_SECRET")

	pods, err := kubernetes.New(kubernetes.Options{Selector: "app=api", Port: 8080})
	if err != nil {
		log.Fatal(err)
	}
	balanced, err := load_balancer.New(load_balancer.Options{
		URL:       "https://api.example.com/internal/peers",
		Advertise: os.Getenv("HOST_IP") + ":8080",
		Secret:    secret,
	})
	if err != nil {
		log.Fatal(err)
	}
	transport, err := token_bucket.NewHTTP(token_bucket.HTTPOptions{Secret: secret})
	if err != nil {
		log.Fatal(err)
	}
	limiter, err := token_bucket.New(token_bucket.Config{
		Rate:      100,
		Burst:     200,
		Discovery: peers.Union(pods, balanced),
		Transport: transport,
		OnError:   func(err error) { log.Print(err) },
	})
	if err != nil {
		log.Fatal(err)
	}

	http.Handle(token_bucket.DefaultPath, transport.Handler(limiter))
	http.Handle("/internal/peers", balanced.Handler())
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !limiter.Take(r.Header.Get("Customer"), 1).Allowed {
			w.WriteHeader(http.StatusTooManyRequests)
		}
	})
	go func() { log.Fatal(http.ListenAndServe(":8080", nil)) }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	limiter.Run(ctx)
}
