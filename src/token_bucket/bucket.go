package token_bucket

import (
	"container/list"
	"math"
	"time"
)

// counterTTL is how long a node's counter is kept after it last advanced.
// Counters stop being relayed, and nodes stop extending their own, at half
// this age. That way a counter is never reintroduced to a node that has
// already forgotten it, where it would look like new consumption.
const counterTTL = 10 * time.Minute

// counter is the total number of tokens one node has admitted for one key.
// Totals rather than increments are exchanged, which makes messages safe to
// lose, repeat and reorder.
type counter struct {
	// epoch identifies a run of the counter. A node starts a new epoch when
	// its history no longer matters.
	epoch    int64
	total    float64
	advanced time.Time
}

// bucket is one node's view of the consumption of one key.
type bucket struct {
	// deficit is how far below full the bucket is. It exceeds the burst when
	// the balance is negative.
	deficit  float64
	refilled time.Time
	counters map[string]counter

	// seq and recent order the buckets that were consumed from locally.
	seq    uint64
	recent *list.Element
}

func (b *bucket) refill(now time.Time, rate float64) {
	if elapsed := now.Sub(b.refilled); elapsed > 0 {
		b.deficit = math.Max(0, b.deficit-elapsed.Seconds()*rate)
		b.refilled = now
	}
}

// merge applies what another node knows to an already refilled bucket.
func (b *bucket) merge(now time.Time, self string, in BucketState) {
	missing := 0.0
	for _, c := range in.Counters {
		if c.Node == self || !(c.Total >= 0) {
			continue
		}
		known, ok := b.counters[c.Node]
		switch {
		case !ok || c.Epoch > known.epoch:
			missing += c.Total
		case c.Epoch == known.epoch && c.Total > known.total:
			missing += c.Total - known.total
		default:
			continue
		}
		b.counters[c.Node] = counter{
			epoch:    c.Epoch,
			total:    c.Total,
			advanced: now.Add(-time.Duration(c.AgeMillis) * time.Millisecond),
		}
	}
	// Some of the consumption we missed, say while partitioned or before we
	// started, may since have been refilled. The sender's deficit accounts for
	// that, so no more than that is still owed.
	b.deficit += math.Max(0, math.Min(missing, in.Deficit))
}

// state describes the bucket to peers. Only the counter of self is included
// unless full is set.
func (b *bucket) state(now time.Time, key, self string, full bool) BucketState {
	out := BucketState{Key: []byte(key), Deficit: b.deficit}
	for node, c := range b.counters {
		age := now.Sub(c.advanced)
		if age > counterTTL/2 || (node != self && !full) {
			continue
		}
		out.Counters = append(out.Counters, CounterState{
			Node: node, Epoch: c.epoch, Total: c.total, AgeMillis: max(0, age.Milliseconds()),
		})
	}
	return out
}
