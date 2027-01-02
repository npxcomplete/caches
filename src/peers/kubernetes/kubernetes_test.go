package kubernetes

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

func Test_ListsRunningPods(t *testing.T) {
	// Given a group of pods in various stages of their life, listed over several
	// pages by an API server that requires a valid token
	token := filepath.Join(t.TempDir(), "token")
	want := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		assert.Equal(t, "/api/v1/namespaces/prod/pods", r.URL.Path)
		assert.Equal(t, "app=api,tier in (web)", r.URL.Query().Get("labelSelector"))
		if r.URL.Query().Get("continue") == "" {
			fmt.Fprint(w, `{"metadata":{"continue":"a&b"},"items":[
				{"metadata":{},"status":{"phase":"Running","podIP":"10.0.0.1"}},
				{"metadata":{},"status":{"phase":"Pending"}},
				{"metadata":{},"status":{"phase":"Succeeded","podIP":"10.0.0.9"}},
				{"metadata":{"deletionTimestamp":"2024-01-01T00:00:00Z"},"status":{"phase":"Running","podIP":"10.0.0.8"}}]}`)
			return
		}
		assert.Equal(t, "a&b", r.URL.Query().Get("continue"))
		fmt.Fprint(w, `{"metadata":{},"items":[{"metadata":{},"status":{"phase":"Running","podIP":"fd00::2"}}]}`)
	}))
	defer server.Close()

	d, err := New(Options{
		Selector: "app=api,tier in (web)", Port: 80, Namespace: "prod",
		APIServer: server.URL, TokenFile: token, Client: server.Client(),
	})
	assert.Nil(t, err)
	// When looking for peers, before and after Kubernetes rotates the token
	// Then only pods that are running and not being deleted are found
	for _, want = range []string{"first", "rotated"} {
		assert.Nil(t, os.WriteFile(token, []byte(want+"\n"), 0o600))
		found, err := d.Peers(context.Background())
		assert.Nil(t, err)
		assert.Equal(t, []string{"10.0.0.1:80", "[fd00::2]:80"}, found)
	}
	// When access is denied
	// Then that is an error and not an empty group
	want = "something else"
	_, err = d.Peers(context.Background())
	assert.NotNil(t, err)
}

func Test_OptionsAreValidated(t *testing.T) {
	// Given a process that should find its peers in Kubernetes
	// When the group of pods is not specified
	// Then startup fails, rather than treat every pod in the namespace as a peer
	_, err := New(Options{Port: 80, Namespace: "prod"})
	assert.NotNil(t, err)
	// Given a process outside of any cluster
	// When it is not told where the API server is
	// Then startup fails
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	_, err = New(Options{Selector: "app=api", Port: 80, Namespace: "prod"})
	assert.NotNil(t, err)
}
