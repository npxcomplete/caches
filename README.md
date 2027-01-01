A slow growing collection of cache algorithms in golang 
and compatible with the genny generics generation tool.
(see examples/generate.go)

Note the use of wrapper types, and the lack of a publicly exported data type.
This is intentional by the maintainers. It is idiomatic in go for consumers to define
the interface of the types they consume, so if for some reason the contract 
of this library changes, that should not impact the expected behavior of 3rd party code.
Though not all of that contract can be communicated in the go type system we wish to get
as much bang for our buck as we can. Additionally the presence of a general cache interface
marginally increases the complexity of using the library. Similarly generation of the 
full implementation has some annoying edge cases where referencing non-generic code such 
as error values results in output that will not compile. Hence, generator targets are 
kept as simple as possible.

# Distributed token bucket

`src/token_bucket` is a rate limiter whose buckets are shared by a cluster of processes, without a central store.
See [example_test.go](src/token_bucket/example_test.go) for a complete setup.

- `Take` is decided locally and never waits for the network. If peers are unreachable, each node enforces the limit alone.
- Consumption is pushed to all peers in the background, every 100ms by default. Between syncs the cluster can admit more
  than the limit, at worst one burst per node.
- That excess is repaid. A sync applies all consumption of the peers, **even if it takes a consumer negative**, and the
  consumer is then denied until the debt is refilled. Local takes never cause debt.
- Messages may be lost, repeated or reordered. Nodes that join or restart are sent the current balances.
- Every node pushes to every other node, so traffic grows with the square of the cluster size.

All nodes must be configured with the same `Rate`, `Burst` and `Secret`. The secret is sent with each request, so use
https where the network between nodes is not trusted.

## Peer discovery

Anything that implements `peers.Discoverer` can supply the peers. Use `peers.Union` to combine several.

| Package | Finds | Needs |
|---|---|---|
| `src/peers/ec2_asg` | running instances in the same AWS EC2 auto scaling group | `ec2:DescribeInstances`; the metadata service, unless `Group` is set |
| `src/peers/kubernetes` | running pods that match a label selector | permission to `list` `pods` in the namespace |
| `src/peers/dns` | members that a DNS record resolves to (A, AAAA or SRV) | a record listing the members, such as a headless service |
| `src/peers/load_balancer` | members behind the same DNS record and load balancer | its `Handler` served through the load balancer, without session affinity |
| `peers.Static` | a fixed list | |

Members must be able to reach each other directly on the discovered addresses. A load balancer is only used to find them.

## Example servers

`examples/cmd` has one small HTTP server per discovery method: `static`, `dns`, `ec2_asg`, `kubernetes` and
`load_balancer`. Each rate limits its `/healthz` endpoint per client address, across all peers. To try it locally:

```sh
export PEER_SECRET=example
go run ./examples/cmd/static -port 8081 -peers localhost:8081,localhost:8082 &
go run ./examples/cmd/static -port 8082 -peers localhost:8081,localhost:8082 &
curl localhost:8081/healthz localhost:8082/healthz
```

The endpoint is limited for demonstration. Real health checks should normally be exempt, as a server that answers them
with 429 may be taken out of service.
