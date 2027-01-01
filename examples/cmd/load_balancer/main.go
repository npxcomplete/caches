// Command load_balancer rate limits /healthz together with the peers behind the
// same DNS record and load balancer.
//
//	PEER_SECRET=example go run ./examples/cmd/load_balancer \
//		-url https://api.example.com -advertise 10.0.0.1:8080
//
// The load balancer must forward /peers to the port of this server, without
// session affinity.
package main

import (
	"flag"
	"log"
	"net/http"
	"strings"

	"github.com/npxcomplete/caches/examples/internal/server"
	"github.com/npxcomplete/caches/src/peers/load_balancer"
)

const path = "/peers"

func main() {
	url := flag.String("url", "", "base URL of the load balancer")
	advertise := flag.String("advertise", "", "host:port at which peers reach this server directly")
	options := server.ParseFlags()
	if *url == "" {
		log.Fatal("-url is required")
	}

	discovery, err := load_balancer.New(load_balancer.Options{
		URL:       strings.TrimSuffix(*url, "/") + path,
		Advertise: *advertise,
		Secret:    options.Secret,
	})
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(path, discovery.Handler())
	if err := server.Run(options, discovery, mux); err != nil {
		log.Fatal(err)
	}
}
