// Command kubernetes rate limits /healthz together with the pods that match a
// label selector.
//
//	PEER_SECRET=example kubernetes -selector app=api
//
// Run it in a pod, whose service account must be allowed to list pods:
//
//	kind: Role
//	apiVersion: rbac.authorization.k8s.io/v1
//	metadata: {name: list-pods}
//	rules:
//	  - {apiGroups: [""], resources: [pods], verbs: [list]}
package main

import (
	"flag"
	"log"
	"net/http"

	"github.com/npxcomplete/caches/examples/internal/server"
	"github.com/npxcomplete/caches/src/peers/kubernetes"
)

func main() {
	selector := flag.String("selector", "", "label selector shared by all peers, such as app=api")
	namespace := flag.String("namespace", "", "namespace of the peers, defaults to that of the current pod")
	options := server.ParseFlags()

	discovery, err := kubernetes.New(kubernetes.Options{
		Selector:  *selector,
		Port:      options.Port,
		Namespace: *namespace,
	})
	if err != nil {
		log.Fatal(err)
	}
	if err := server.Run(options, discovery, http.NewServeMux()); err != nil {
		log.Fatal(err)
	}
}
