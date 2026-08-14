// Package kube builds the API clients the lab uses and instruments them so the
// cost of every request is observable.
package kube

import (
	"fmt"
	"net/http"
	"sync/atomic"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Counter accumulates what a client actually pulled over the wire.
//
// Headlamp talks to the API server as a JSON client through its own proxy, so
// response bytes are counted after transfer decoding but before deserialisation,
// which is the number that decides how heavy a plugin view feels.
type Counter struct {
	requests  atomic.Int64
	respBytes atomic.Int64
}

// Requests returns the number of round trips recorded so far.
func (c *Counter) Requests() int64 { return c.requests.Load() }

// ResponseBytes returns the total response body size recorded so far.
func (c *Counter) ResponseBytes() int64 { return c.respBytes.Load() }

// Reset zeroes the counter so a single client can measure successive strategies.
func (c *Counter) Reset() {
	c.requests.Store(0)
	c.respBytes.Store(0)
}

// countingTransport records each response body's length as it is read.
type countingTransport struct {
	inner   http.RoundTripper
	counter *Counter
}

func (t *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.inner.RoundTrip(req)
	if err != nil {
		return resp, err
	}

	t.counter.requests.Add(1)
	resp.Body = &countingBody{inner: resp.Body, counter: t.counter}

	return resp, nil
}

// Clients bundles everything the lab needs against one cluster.
type Clients struct {
	// Typed is used for core objects such as Nodes.
	Typed kubernetes.Interface
	// Dynamic is used for the NRC custom resources, which keeps the lab
	// independent of the controller's Go types and of whichever CRD revision
	// happens to be installed.
	Dynamic dynamic.Interface
	// Config is the rest config the clients were built from, reusable for
	// direct requests such as scraping the controller's metrics endpoint.
	Config *rest.Config
	// Counter observes both clients above.
	Counter *Counter
}

// New builds instrumented clients from a kubeconfig context.
//
// An empty kubeconfig path falls back to the usual loading rules, and an empty
// context uses whichever context that kubeconfig marks as current.
func New(kubeconfig, context string) (*Clients, error) {
	loading := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfig != "" {
		loading.ExplicitPath = kubeconfig
	}

	overrides := &clientcmd.ConfigOverrides{}
	if context != "" {
		overrides.CurrentContext = context
	}

	config, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loading, overrides).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("loading kubeconfig: %w", err)
	}

	// The lab deliberately drives the API server hard while seeding, and the
	// default client-side limiter would otherwise show up in the measurements as
	// if it were server latency.
	config.QPS = 200
	config.Burst = 400

	// Headlamp reads JSON, so measuring protobuf would understate the payload a
	// plugin view actually costs.
	config.ContentType = "application/json"

	counter := &Counter{}
	config.Wrap(func(rt http.RoundTripper) http.RoundTripper {
		return &countingTransport{inner: rt, counter: counter}
	})

	typed, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("building typed client: %w", err)
	}

	dyn, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("building dynamic client: %w", err)
	}

	return &Clients{Typed: typed, Dynamic: dyn, Config: config, Counter: counter}, nil
}
