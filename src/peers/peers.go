// Package peers defines how a process finds the other members of its cluster.
// Implementations for specific environments live in the sub-packages, so that
// using one does not compile in the dependencies of the others.
package peers

import (
	"context"
	"errors"
	"sort"
	"sync"
)

// Discoverer finds the current members of a cluster.
//
// Peers returns "host:port" addresses at which each member can be reached
// directly. The result may include the calling process, consumers must cope
// with finding themselves. When the error is non-nil the addresses are still
// valid but possibly incomplete, so consumers should add them to what they
// already know rather than treat missing addresses as departed members.
type Discoverer interface {
	Peers(ctx context.Context) ([]string, error)
}

// Static is a fixed list of addresses.
type Static []string

// see Discoverer for contract
func (s Static) Peers(context.Context) ([]string, error) {
	return append([]string(nil), s...), nil
}

// Union merges the members found by several discoverers, for clusters that
// span more than one environment. All sources are queried concurrently and one
// failing does not hide the members found by the others.
func Union(sources ...Discoverer) Discoverer {
	return union(sources)
}

type union []Discoverer

// see Discoverer for contract
func (u union) Peers(ctx context.Context) ([]string, error) {
	found := make([][]string, len(u))
	errs := make([]error, len(u))
	var wg sync.WaitGroup
	for i, source := range u {
		wg.Add(1)
		go func() {
			defer wg.Done()
			found[i], errs[i] = source.Peers(ctx)
		}()
	}
	wg.Wait()

	seen := map[string]bool{}
	merged := []string{}
	for _, addresses := range found {
		for _, address := range addresses {
			if !seen[address] {
				seen[address] = true
				merged = append(merged, address)
			}
		}
	}
	sort.Strings(merged)
	return merged, errors.Join(errs...)
}
