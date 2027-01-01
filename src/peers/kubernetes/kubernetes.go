// Package kubernetes discovers the members of a group of pods.
//
// It makes a single, simple API call, so it talks to the API server directly
// rather than depend on client-go. The pod's service account needs permission
// to "list" the "pods" resource in the namespace.
package kubernetes

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const serviceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// Options configures New. Only Selector and Port are needed inside a cluster.
type Options struct {
	// Selector is the label selector shared by the group, for example
	// "app=api" or, for a PodGroup, "scheduling.x-k8s.io/pod-group=name".
	Selector string
	// Port that members listen on.
	Port int
	// Namespace defaults to the namespace of the current pod.
	Namespace string

	// APIServer is a base URL, defaulting to the in-cluster API server.
	APIServer string
	// TokenFile holds the bearer token and defaults to the service account
	// token. It is read for every request since Kubernetes rotates it.
	TokenFile string
	// Client defaults to one that trusts the service account's CA.
	Client *http.Client
}

// Discovery implements peers.Discoverer.
type Discovery struct{ options Options }

// New returns a discoverer for the running pods that match a label selector.
func New(options Options) (*Discovery, error) {
	if options.Selector == "" {
		return nil, errors.New("kubernetes: Selector is required")
	}
	if options.Port < 1 || options.Port > 65535 {
		return nil, errors.New("kubernetes: Port is out of range")
	}
	if options.Namespace == "" {
		raw, err := os.ReadFile(filepath.Join(serviceAccountDir, "namespace"))
		if err != nil {
			return nil, fmt.Errorf("kubernetes: finding namespace: %w", err)
		}
		options.Namespace = strings.TrimSpace(string(raw))
	}
	if options.APIServer == "" {
		host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
		if host == "" || port == "" {
			return nil, errors.New("kubernetes: not running in a cluster and APIServer is not set")
		}
		options.APIServer = "https://" + net.JoinHostPort(host, port)
	}
	if options.TokenFile == "" {
		options.TokenFile = filepath.Join(serviceAccountDir, "token")
	}
	if options.Client == nil {
		pem, err := os.ReadFile(filepath.Join(serviceAccountDir, "ca.crt"))
		if err != nil {
			return nil, fmt.Errorf("kubernetes: reading CA: %w", err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("kubernetes: service account CA holds no certificates")
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{RootCAs: roots}
		options.Client = &http.Client{Transport: transport, Timeout: 30 * time.Second}
	}
	return &Discovery{options}, nil
}

type podList struct {
	Metadata struct {
		Continue string `json:"continue"`
	} `json:"metadata"`
	Items []struct {
		Metadata struct {
			DeletionTimestamp *string `json:"deletionTimestamp"`
		} `json:"metadata"`
		Status struct {
			Phase string `json:"phase"`
			PodIP string `json:"podIP"`
		} `json:"status"`
	} `json:"items"`
}

// see peers.Discoverer for contract
func (d *Discovery) Peers(ctx context.Context) ([]string, error) {
	var found []string
	next := ""
	for {
		page, err := d.list(ctx, next)
		if err != nil {
			return found, fmt.Errorf("kubernetes: listing pods: %w", err)
		}
		for _, pod := range page.Items {
			// Readiness is ignored on purpose, an unready pod may still have
			// consumption to share.
			if pod.Status.Phase == "Running" && pod.Status.PodIP != "" && pod.Metadata.DeletionTimestamp == nil {
				found = append(found, net.JoinHostPort(pod.Status.PodIP, strconv.Itoa(d.options.Port)))
			}
		}
		if next = page.Metadata.Continue; next == "" {
			return found, nil
		}
	}
}

func (d *Discovery) list(ctx context.Context, next string) (page podList, err error) {
	token, err := os.ReadFile(d.options.TokenFile)
	if err != nil {
		return page, err
	}
	query := url.Values{"labelSelector": {d.options.Selector}, "limit": {"500"}}
	if next != "" {
		query.Set("continue", next)
	}
	target := fmt.Sprintf("%s/api/v1/namespaces/%s/pods?%s",
		strings.TrimSuffix(d.options.APIServer, "/"), url.PathEscape(d.options.Namespace), query.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return page, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	resp, err := d.options.Client.Do(req)
	if err != nil {
		return page, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return page, fmt.Errorf("unexpected status %s", resp.Status)
	}
	err = json.NewDecoder(resp.Body).Decode(&page)
	return page, err
}
