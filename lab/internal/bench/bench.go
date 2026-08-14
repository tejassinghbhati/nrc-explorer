// Package bench measures what each candidate datasource costs a Headlamp
// plugin, at a fleet size the maintainers care about.
//
// The question this exists to answer is the one open on
// kubernetes-sigs/node-readiness-controller#327: whether the plugin should join
// rules against nodes in the browser, read the per-node NodeReadinessEvaluation
// proposed in #345, or take fleet rollups from the metrics described in #344.
// Each strategy below is one of those answers, measured rather than argued.
package bench

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tejassinghbhati/nrc-explorer/lab/internal/eval"
	"github.com/tejassinghbhati/nrc-explorer/lab/internal/kube"
	"github.com/tejassinghbhati/nrc-explorer/lab/internal/promscrape"
	"github.com/tejassinghbhati/nrc-explorer/lab/internal/seed"
)

// View names the screen a strategy would serve, because the right answer
// differs between the cluster page and the node drill-down.
type View string

const (
	// ViewCluster is the page listing every rule and its fleet impact.
	ViewCluster View = "cluster"
	// ViewNode is the drill-down answering why one node is not accepting
	// workloads.
	ViewNode View = "node"
)

// Measurement is one strategy's cost.
type Measurement struct {
	Strategy string `json:"strategy"`
	View     View   `json:"view"`
	// Source names the upstream proposal the strategy depends on, or the
	// current API when it needs nothing new.
	Source string `json:"source"`
	// Requests is how many round trips the strategy made.
	Requests int64 `json:"requests"`
	// ResponseBytes is what the client had to pull to answer the question.
	ResponseBytes int64 `json:"responseBytes"`
	// Duration is wall clock time for the whole strategy.
	Duration time.Duration `json:"durationNanos"`
	// DurationHuman is the same number in a form worth reading in a table.
	DurationHuman string `json:"duration"`
	// Objects is how many API objects the client had to decode.
	Objects int `json:"objects"`
	// Note carries anything a reader needs in order not to misread the row.
	Note string `json:"note,omitempty"`
}

// Report is a full run at one fleet size.
type Report struct {
	Nodes        int           `json:"nodes"`
	Rules        int           `json:"rules"`
	TargetNode   string        `json:"targetNode"`
	Measurements []Measurement `json:"measurements"`
	Metrics      *promscrape.Result `json:"metrics,omitempty"`
}

// Bench runs the strategies against one cluster.
type Bench struct {
	clients *kube.Clients
	// metricsNamespace and metricsService locate the controller's metrics
	// endpoint, which is reached through the API server's service proxy so the
	// bench needs no port-forward and no second set of credentials.
	metricsNamespace string
	metricsService   string
	metricsPort      string
}

// New returns a Bench.
func New(clients *kube.Clients, namespace, service, port string) *Bench {
	return &Bench{
		clients:          clients,
		metricsNamespace: namespace,
		metricsService:   service,
		metricsPort:      port,
	}
}

// Run measures every strategy and returns the report.
//
// targetNode is the node the drill-down strategies fetch. Passing an empty
// string picks the first synthetic node, which keeps a run reproducible.
func (b *Bench) Run(ctx context.Context, targetNode string) (*Report, error) {
	report := &Report{TargetNode: targetNode}

	clusterJoin, nodes, rules, err := b.clusterJoin(ctx)
	if err != nil {
		return nil, err
	}

	report.Nodes = len(nodes)
	report.Rules = len(rules)
	report.Measurements = append(report.Measurements, clusterJoin)

	if report.TargetNode == "" && len(nodes) > 0 {
		report.TargetNode = firstSynthetic(nodes)
	}

	metricsMeasurement, metrics, err := b.clusterMetrics(ctx)
	if err != nil {
		// A cluster without the metrics endpoint exposed is a legitimate
		// configuration, and the remaining strategies still stand on their own.
		metricsMeasurement.Note = fmt.Sprintf("unavailable: %v", err)
	}

	report.Metrics = metrics
	report.Measurements = append(report.Measurements, metricsMeasurement)

	nodeJoin, err := b.nodeJoin(ctx, report.TargetNode)
	if err != nil {
		return nil, err
	}

	report.Measurements = append(report.Measurements, nodeJoin)

	nodeEvaluation, err := b.nodeEvaluation(ctx, report.TargetNode)
	if err != nil {
		nodeEvaluation.Note = fmt.Sprintf("unavailable: %v", err)
	}

	report.Measurements = append(report.Measurements, nodeEvaluation)

	stateQuery, err := b.evaluationsByState(ctx)
	if err != nil {
		stateQuery.Note = fmt.Sprintf("unavailable: %v", err)
	}

	report.Measurements = append(report.Measurements, stateQuery)

	return report, nil
}

// clusterJoin measures the cluster page built the only way today's API allows:
// list every rule, list every node, and evaluate the selectors and conditions
// in the client.
func (b *Bench) clusterJoin(ctx context.Context) (Measurement, []corev1.Node, []eval.Rule, error) {
	b.clients.Counter.Reset()
	started := time.Now()

	ruleList, err := b.clients.Dynamic.Resource(seed.RuleGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return Measurement{}, nil, nil, fmt.Errorf("listing rules: %w", err)
	}

	rules := make([]eval.Rule, 0, len(ruleList.Items))
	for i := range ruleList.Items {
		rule, err := eval.RuleFromUnstructured(&ruleList.Items[i])
		if err != nil {
			return Measurement{}, nil, nil, fmt.Errorf("decoding rule: %w", err)
		}

		rules = append(rules, rule)
	}

	nodeList, err := b.clients.Typed.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return Measurement{}, nil, nil, fmt.Errorf("listing nodes: %w", err)
	}

	// The join itself is included in the timing on purpose: in a plugin this
	// runs on the main thread, and at fleet scale it is not free.
	eval.Join(nodeList.Items, rules)

	measurement := b.finish(Measurement{
		Strategy: "rule-join",
		View:     ViewCluster,
		Source:   "current API",
		Objects:  len(nodeList.Items) + len(rules),
		Note:     "lists every node in the cluster and evaluates every rule against it",
	}, started)

	return measurement, nodeList.Items, rules, nil
}

// clusterMetrics measures the same page built from the controller's metrics.
func (b *Bench) clusterMetrics(ctx context.Context) (Measurement, *promscrape.Result, error) {
	measurement := Measurement{
		Strategy: "metrics-rollup",
		View:     ViewCluster,
		Source:   "#344 observability design",
		Note:     "one scrape of the controller's exposition endpoint, no per-node objects",
	}

	b.clients.Counter.Reset()
	started := time.Now()

	body, err := b.clients.Typed.CoreV1().
		Services(b.metricsNamespace).
		ProxyGet("http", b.metricsService, b.metricsPort, "/metrics", nil).
		DoRaw(ctx)
	if err != nil {
		return measurement, nil, fmt.Errorf("proxying to metrics service: %w", err)
	}

	parsed, err := promscrape.Parse(body)
	if err != nil {
		return measurement, nil, err
	}

	measurement.Objects = parsed.Series

	return b.finish(measurement, started), parsed, nil
}

// nodeJoin measures the drill-down without any per-node object: the client
// still needs every rule, and then the node itself.
func (b *Bench) nodeJoin(ctx context.Context, nodeName string) (Measurement, error) {
	b.clients.Counter.Reset()
	started := time.Now()

	ruleList, err := b.clients.Dynamic.Resource(seed.RuleGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return Measurement{}, fmt.Errorf("listing rules: %w", err)
	}

	node, err := b.clients.Typed.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	if err != nil {
		return Measurement{}, fmt.Errorf("getting node %s: %w", nodeName, err)
	}

	for i := range ruleList.Items {
		rule, err := eval.RuleFromUnstructured(&ruleList.Items[i])
		if err != nil {
			return Measurement{}, fmt.Errorf("decoding rule: %w", err)
		}

		if eval.MatchesSelector(node, rule.Spec.NodeSelector) {
			eval.EvaluateNode(node, rule)
		}
	}

	return b.finish(Measurement{
		Strategy: "node-join",
		View:     ViewNode,
		Source:   "current API",
		Objects:  len(ruleList.Items) + 1,
		Note:     "one node plus every rule, re-evaluated in the client",
	}, started), nil
}

// nodeEvaluation measures the drill-down served by a single NodeReadinessEvaluation.
func (b *Bench) nodeEvaluation(ctx context.Context, nodeName string) (Measurement, error) {
	measurement := Measurement{
		Strategy: "nre-get",
		View:     ViewNode,
		Source:   "#345 NodeReadinessEvaluation",
		Note:     "one get, already folded per node by the controller",
	}

	b.clients.Counter.Reset()
	started := time.Now()

	if _, err := b.clients.Dynamic.Resource(seed.EvaluationGVR).
		Get(ctx, nodeName, metav1.GetOptions{}); err != nil {
		return measurement, fmt.Errorf("getting evaluation %s: %w", nodeName, err)
	}

	measurement.Objects = 1

	return b.finish(measurement, started), nil
}

// evaluationsByState measures a fleet query that leans on the selectable field
// declared on the proposed CRD.
//
// This matters because it is the one API-only way to answer "which nodes are
// held right now" without pulling the whole fleet: the field selector is
// evaluated server side, so the client pays only for the nodes that are
// actually in that state.
func (b *Bench) evaluationsByState(ctx context.Context) (Measurement, error) {
	measurement := Measurement{
		Strategy: "nre-field-selector",
		View:     ViewCluster,
		Source:   "#345 selectable field status.state",
		Note:     "server-side filter to NotReady nodes only",
	}

	b.clients.Counter.Reset()
	started := time.Now()

	list, err := b.clients.Dynamic.Resource(seed.EvaluationGVR).
		List(ctx, metav1.ListOptions{FieldSelector: "status.state=NotReady"})
	if err != nil {
		return measurement, fmt.Errorf("listing evaluations by state: %w", err)
	}

	measurement.Objects = len(list.Items)

	return b.finish(measurement, started), nil
}

// finish stamps a measurement with what the counter observed.
func (b *Bench) finish(measurement Measurement, started time.Time) Measurement {
	elapsed := time.Since(started)

	measurement.Requests = b.clients.Counter.Requests()
	measurement.ResponseBytes = b.clients.Counter.ResponseBytes()
	measurement.Duration = elapsed
	measurement.DurationHuman = elapsed.Round(time.Millisecond).String()

	return measurement
}

// firstSynthetic prefers a node the lab created, so a run on a cluster that
// also has real nodes still drills into a node with rules attached.
func firstSynthetic(nodes []corev1.Node) string {
	for i := range nodes {
		if _, ok := nodes[i].Labels[seed.LabelManaged]; ok {
			return nodes[i].Name
		}
	}

	if len(nodes) > 0 {
		return nodes[0].Name
	}

	return ""
}
