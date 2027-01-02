package peers_test

import (
	"context"
	"errors"
	"testing"

	"github.com/npxcomplete/caches/src/peers"
	"github.com/stretchr/testify/assert"
)

type broken struct{}

func (broken) Peers(context.Context) ([]string, error) {
	return []string{"c:1"}, errors.New("broken")
}

func Test_UnionMergesAndSurvivesFailure(t *testing.T) {
	// Given a cluster that spans several environments
	// When all of their discovery methods work
	// Then the result is every peer, without duplicates
	found, err := peers.Union(peers.Static{"b:1", "a:1"}, peers.Static{"a:1"}).Peers(context.Background())
	assert.Nil(t, err)
	assert.Equal(t, []string{"a:1", "b:1"}, found)

	// When one of the methods fails
	// Then the failure is reported without hiding peers that were found
	found, err = peers.Union(broken{}, peers.Static{"a:1"}).Peers(context.Background())
	assert.NotNil(t, err)
	assert.Equal(t, []string{"a:1", "c:1"}, found)
}
