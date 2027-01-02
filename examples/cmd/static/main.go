// Command static rate limits /healthz together with a fixed list of peers.
//
// It is the easiest example to try, as it needs nothing but a shell:
//
//	export PEER_SECRET=example
//	go run ./examples/cmd/static -port 8081 -peers localhost:8081,localhost:8082 &
//	go run ./examples/cmd/static -port 8082 -peers localhost:8081,localhost:8082 &
//	curl localhost:8081/healthz localhost:8082/healthz
package main

import (
	"flag"
	"log"
	"net/http"
	"strings"

	"github.com/npxcomplete/caches/examples/internal/server"
	"github.com/npxcomplete/caches/src/peers"
)

func main() {
	list := flag.String("peers", "", "comma separated host:port of every peer, may include this one")
	options := server.ParseFlags()

	var discovery peers.Static
	if *list != "" {
		discovery = strings.Split(*list, ",")
	}
	if err := server.Run(options, discovery, http.NewServeMux()); err != nil {
		log.Fatal(err)
	}
}
