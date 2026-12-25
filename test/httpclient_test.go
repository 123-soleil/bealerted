package test

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/bealerted/bealerted/internal/cluster"
	"github.com/bealerted/bealerted/internal/httpclient"
)

// The last slash of an address may matter: some servers redirect without it.
func TestHTTPClientAddress(t *testing.T) {
	server := newChatServer(t)
	for _, tt := range []struct{ base, path, want string }{
		{"/targets/", "", "/targets/"}, {"/a//b?c=d", "", "/a//b?c=d"}, {"/prefix/", "api/v1", "/prefix/api/v1"}, {"", "", "/"},
	} {
		u, err := url.Parse(server.URL + tt.base)
		if err != nil {
			t.Fatal(err)
		}
		client, err := httpclient.New(httpclient.Config{URL: u, Timeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Do(context.Background(), httpclient.Request{Method: http.MethodGet, Path: tt.path}); err != nil {
			t.Fatal(err)
		}
		if all := server.all(); all[len(all)-1].uri != tt.want {
			t.Errorf("%s with %q: %s, want %s", tt.base, tt.path, all[len(all)-1].uri, tt.want)
		}
	}
}

// The same address twice would break the metrics.
func TestClusterSamePeer(t *testing.T) {
	address := func(host string) *url.URL { return &url.URL{Scheme: "http", Host: host} }
	c, err := cluster.New[int, int](cluster.Options{Peers: []*url.URL{address("a"), address("b"), address("a")}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if peers := c.Status().Peers; len(peers) != 2 {
		t.Errorf("peers = %v", peers)
	}
}
