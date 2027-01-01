// Command dns rate limits /healthz together with the peers that a DNS record
// resolves to.
//
//	PEER_SECRET=example go run ./examples/cmd/dns -name api.internal
//
// The record must list the peers themselves, as a Kubernetes headless service
// does. See the load_balancer example for records that do not.
package main

import (
	"flag"
	"log"
	"net/http"

	"github.com/npxcomplete/caches/examples/internal/server"
	"github.com/npxcomplete/caches/src/peers/dns"
)

func main() {
	name := flag.String("name", "", "DNS record shared by all peers")
	srv := flag.Bool("srv", false, "look up an SRV record, which also supplies the ports of peers")
	options := server.ParseFlags()

	port := options.Port
	if *srv {
		port = 0
	}
	discovery, err := dns.New(dns.Options{Name: *name, Port: port})
	if err != nil {
		log.Fatal(err)
	}
	if err := server.Run(options, discovery, http.NewServeMux()); err != nil {
		log.Fatal(err)
	}
}
