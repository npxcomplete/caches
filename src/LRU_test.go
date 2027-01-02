package caches_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	caches "github.com/npxcomplete/caches/src"
	thread_safe "github.com/npxcomplete/caches/src/thread_safe"
)

func Test_AddToEmptyCache(t *testing.T) {
	// Given an empty cache
	var kvLRU caches.Interface[int, string] = caches.NewLRUCache[int, string](2)

	// When a value is stored
	kvLRU.Put(5, "hello")

	// Then it can be retrieved by its key
	v, err := kvLRU.Get(5)
	assert.Equal(t, "hello", v)
	assert.Nil(t, err)

	// Then other keys remain missing, which is reported as an error
	v, err = kvLRU.Get(6)
	assert.NotNil(t, err)
}

func Test_AddToFullCache(t *testing.T) {
	// Given a cache that is filled to capacity
	var kvLRU caches.Interface[int, string] = caches.NewLRUCache[int, string](2)

	kvLRU.Put(5, "hello")
	kvLRU.Put(6, "world")
	// When another value is stored
	kvLRU.Put(7, "!")

	// Then the cache stays within its capacity by evicting the oldest value, and
	// keeps the more recent ones
	var value string
	var err error

	value, err = kvLRU.Get(6)
	assert.Equal(t, "world", value)
	assert.Nil(t, err)

	value, err = kvLRU.Get(7)
	assert.Equal(t, "!", value)
	assert.Nil(t, err)

	value, err = kvLRU.Get(5)
	assert.NotNil(t, err, "earlier value must be evicted")
}

func Test_QueriedValuesReset(t *testing.T) {
	// Given a full cache, in which the oldest value was read most recently
	var kvLRU caches.Interface[int, string] = caches.NewLRUCache[int, string](2)

	kvLRU.Put(5, "hello")
	kvLRU.Put(6, "world")
	kvLRU.Get(5)

	// When another value is stored
	kvLRU.Put(7, "!")

	// Then eviction follows use rather than age: the value that was read is kept,
	// and the one that was not is evicted
	var value string
	var err error

	value, err = kvLRU.Get(5)
	assert.Equal(t, "hello", value)
	assert.Nil(t, err)

	value, err = kvLRU.Get(7)
	assert.Equal(t, "!", value)
	assert.Nil(t, err)

	value, err = kvLRU.Get(6)
	assert.NotNil(t, err)
}

func Test_ValueNeverPresent(t *testing.T) {
	// Given a cache that holds some values
	var kvLRU caches.Interface[int, string] = caches.NewLRUCache[int, string](2)

	kvLRU.Put(5, "hello")
	kvLRU.Put(6, "world")

	// When asking for a key that was never stored
	var err error

	_, err = kvLRU.Get(12)
	// Then it is reported as missing, rather than as a zero value
	assert.NotNil(t, err)
}

func Test_RangeVisitsAll(t *testing.T) {
	// Given a cache that holds some values
	var kvLRU caches.Interface[int, string] = caches.NewLRUCache[int, string](2)

	kvLRU.Put(1, "a")
	kvLRU.Put(2, "b")

	// When iterating over it without stopping
	visited := make(map[int]string)
	kvLRU.Range(func(k int, v string) bool {
		visited[k] = v
		return true
	})

	// Then every key is visited, along with its own value
	assert.Equal(t, 2, len(visited))
	assert.Equal(t, "a", visited[1])
	assert.Equal(t, "b", visited[2])
}

func Test_RangeEarlyExit(t *testing.T) {
	// Given a cache that holds several values
	var kvLRU caches.Interface[int, string] = caches.NewLRUCache[int, string](3)
	kvLRU.Put(1, "a")
	kvLRU.Put(2, "b")
	kvLRU.Put(3, "c")

	// When the caller asks to stop at the first one
	count := 0
	kvLRU.Range(func(k int, v string) bool {
		count++
		return false
	})

	// Then no more are visited, so searching need not visit the entire cache
	assert.Equal(t, 1, count)
}

func Test_RangeThreadSafeWrappers(t *testing.T) {
	// Given a cache behind each of the thread safe wrappers
	cache := caches.NewLRUCache[int, string](2)
	cache.Put(1, "a")
	cache.Put(2, "b")

	guard := thread_safe.NewGuardedCache[int, string](cache)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	band := thread_safe.NewOutOfBandCache[int, string](ctx, cache)

	// When iterating through the wrappers
	countGuard := 0
	guard.Range(func(k int, v string) bool {
		countGuard++
		return true
	})

	countBand := 0
	band.Range(func(k int, v string) bool {
		countBand++
		return true
	})

	// Then they visit everything, just as the cache itself does
	assert.Equal(t, 2, countGuard)
	assert.Equal(t, 2, countBand)
}
