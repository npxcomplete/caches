package token_bucket

import (
	"context"
	"errors"
	"net/http"

	"github.com/npxcomplete/caches/src/internal/peer_http"
)

// DefaultPath is where HTTP expects peers to serve their handler.
const DefaultPath = "/token_bucket/sync"

// HTTPOptions configures NewHTTP.
type HTTPOptions struct {
	// Secret is shared by all nodes. It is required, since anyone able to push
	// could put any consumer into debt. Use the https Scheme if the network
	// between nodes is not trusted to keep it.
	Secret string
	// Scheme defaults to "http".
	Scheme string
	// Path defaults to DefaultPath.
	Path string
	// Client defaults to one that ignores proxy settings.
	Client *http.Client
}

// HTTP is a Transport that posts JSON to peers.
type HTTP struct{ options HTTPOptions }

// NewHTTP returns a Transport. Every node must also serve Handler at Path, on
// the address that its peers discover.
func NewHTTP(options HTTPOptions) (*HTTP, error) {
	if options.Secret == "" {
		return nil, errors.New("token_bucket: Secret is required")
	}
	if options.Scheme == "" {
		options.Scheme = "http"
	}
	if options.Path == "" {
		options.Path = DefaultPath
	}
	if options.Client == nil {
		options.Client = &http.Client{Transport: peer_http.NewTransport()}
	}
	return &HTTP{options}, nil
}

// see Transport for contract
func (h *HTTP) Push(ctx context.Context, address string, message Message) (reply Reply, err error) {
	err = peer_http.Post(ctx, h.options.Client, h.options.Scheme+"://"+address+h.options.Path, h.options.Secret, message, &reply)
	if err == nil && reply.Node == "" {
		err = errors.New("peer did not identify itself")
	}
	return reply, err
}

// Handler receives the pushes of peers on behalf of the limiter.
func (h *HTTP) Handler(limiter *Limiter) http.Handler {
	return peer_http.Handler(h.options.Secret, limiter.Receive)
}
