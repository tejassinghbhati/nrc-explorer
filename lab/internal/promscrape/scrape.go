// Package promscrape reads the controller's own Prometheus endpoint, which is
// the third datasource a plugin could build fleet rollups on.
package promscrape

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
)

// Result is what one scrape cost and what it yielded.
type Result struct {
	// Bytes is the size of the exposition payload.
	Bytes int `json:"bytes"`
	// Families is the number of distinct metric families returned.
	Families int `json:"families"`
	// Series is the number of individual time series across all families.
	Series int `json:"series"`
	// RollupBytes is how much of the payload is the rollup metric itself.
	//
	// It is reported separately because the exposition endpoint has no way to
	// return a subset: a client that wants this one gauge still pays for every
	// Go runtime and workqueue metric the controller exports.
	RollupBytes int `json:"rollupBytes"`
	// Rollup is the per-rule, per-state node count derived from
	// node_readiness_nodes_by_state, which is the fleet view a cluster page
	// needs.
	Rollup map[string]float64 `json:"rollup"`
}

// RollupMetric is the gauge the controller exports for fleet state. Reading it
// is the only way to answer "how many nodes is this rule holding" without
// listing every node.
const RollupMetric = "node_readiness_nodes_by_state"

// Fetch retrieves an exposition payload over plain HTTP.
//
// The bench reaches the controller through the API server's service proxy
// instead, so this exists for the case where the endpoint is already reachable,
// such as a port-forward opened by hand.
func Fetch(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("building request: %w", err)
	}

	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("scraping %s: %w", url, err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("scraping %s: unexpected status %s", url, response.Status)
	}

	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", url, err)
	}

	return body, nil
}

// Parse turns an exposition payload into the rollup a cluster view would show.
//
// The rollup is keyed by "rule/state" rather than by a struct so the result
// serialises straight to JSON for the results file.
func Parse(body []byte) (*Result, error) {
	// The zero value of TextParser carries an invalid name validation scheme and
	// panics on the first metric name it sees, so the scheme has to be chosen
	// explicitly. UTF-8 is what a current Prometheus server would use.
	parser := expfmt.NewTextParser(model.UTF8Validation)

	families, err := parser.TextToMetricFamilies(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("parsing exposition: %w", err)
	}

	result := &Result{
		Bytes:    len(body),
		Families: len(families),
		Rollup:   map[string]float64{},
	}

	for name, family := range families {
		result.Series += len(family.Metric)

		if name != RollupMetric {
			continue
		}

		var encoded bytes.Buffer
		if err := expfmt.NewEncoder(&encoded, expfmt.NewFormat(expfmt.TypeTextPlain)).Encode(family); err != nil {
			return nil, fmt.Errorf("re-encoding %s: %w", name, err)
		}

		result.RollupBytes = encoded.Len()

		for _, metric := range family.Metric {
			rule, state := "", ""

			for _, label := range metric.Label {
				switch label.GetName() {
				case "rule", "rule_name":
					rule = label.GetValue()
				case "state":
					state = label.GetValue()
				}
			}

			result.Rollup[rule+"/"+state] += metricValue(metric)
		}
	}

	return result, nil
}

// metricValue reads whichever value field the sample type carries.
func metricValue(metric *dto.Metric) float64 {
	switch {
	case metric.Gauge != nil:
		return metric.Gauge.GetValue()
	case metric.Counter != nil:
		return metric.Counter.GetValue()
	case metric.Untyped != nil:
		return metric.Untyped.GetValue()
	default:
		return 0
	}
}
