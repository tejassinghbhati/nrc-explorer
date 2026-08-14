// Command nrc-lab seeds a cluster with a synthetic node fleet gated by
// node-readiness-controller rules, and measures what each candidate datasource
// costs a Headlamp plugin that has to render it.
//
// Usage:
//
//	nrc-lab seed  --nodes 500 --rules 20 --evaluations
//	nrc-lab bench --out docs/results/bench-500.json
//	nrc-lab flip  --ready --count 50
//	nrc-lab clean
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"text/tabwriter"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tejassinghbhati/nrc-explorer/lab/internal/bench"
	"github.com/tejassinghbhati/nrc-explorer/lab/internal/eval"
	"github.com/tejassinghbhati/nrc-explorer/lab/internal/kube"
	"github.com/tejassinghbhati/nrc-explorer/lab/internal/seed"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "nrc-lab: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) < 2 {
		usage()

		return errors.New("a subcommand is required")
	}

	// Ctrl-C during a 500 node seed should stop cleanly rather than leave the
	// cluster half populated with no way to tell how far it got.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch os.Args[1] {
	case "seed":
		return runSeed(ctx, os.Args[2:])
	case "bench":
		return runBench(ctx, os.Args[2:])
	case "flip":
		return runFlip(ctx, os.Args[2:])
	case "clean":
		return runClean(ctx, os.Args[2:])
	case "-h", "--help", "help":
		usage()

		return nil
	default:
		usage()

		return fmt.Errorf("unknown subcommand %q", os.Args[1])
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `nrc-lab measures what a Headlamp plugin pays to render node-readiness state.

Subcommands:
  seed    create synthetic nodes, rules, and optionally NodeReadinessEvaluations
  bench   measure each candidate datasource and write a results file
  flip    move node conditions between satisfied and failing while a view is open
  clean   delete everything the lab created

Run "nrc-lab <subcommand> -h" for the flags of each.
`)
}

// clusterFlags are shared by every subcommand.
type clusterFlags struct {
	kubeconfig string
	context    string
}

func bindClusterFlags(set *flag.FlagSet) *clusterFlags {
	flags := &clusterFlags{}
	set.StringVar(&flags.kubeconfig, "kubeconfig", "", "path to a kubeconfig (defaults to the usual loading rules)")
	set.StringVar(&flags.context, "context", "", "kubeconfig context to use (defaults to the current context)")

	return flags
}

func runSeed(ctx context.Context, args []string) error {
	set := flag.NewFlagSet("seed", flag.ExitOnError)
	cluster := bindClusterFlags(set)

	nodes := set.Int("nodes", 50, "number of synthetic nodes to create")
	rules := set.Int("rules", 5, "number of NodeReadinessRules to create")
	readyFraction := set.Float64("ready-fraction", 0.4, "share of nodes whose conditions are satisfied")
	evaluations := set.Bool("evaluations", false, "also write a NodeReadinessEvaluation per node (requires the #345 CRD)")

	if err := set.Parse(args); err != nil {
		return err
	}

	clients, err := kube.New(cluster.kubeconfig, cluster.context)
	if err != nil {
		return err
	}

	seeder := seed.New(clients)
	started := time.Now()

	ruleNames, err := seeder.Rules(ctx, *rules)
	if err != nil {
		return err
	}

	fmt.Printf("created %d rules\n", len(ruleNames))

	if err := seeder.Nodes(ctx, *nodes, *readyFraction); err != nil {
		return err
	}

	fmt.Printf("created %d nodes in %s\n", *nodes, time.Since(started).Round(time.Millisecond))

	if !*evaluations {
		return nil
	}

	nodeList, err := clients.Typed.CoreV1().Nodes().List(ctx, metav1.ListOptions{
		LabelSelector: seed.LabelManaged + "=true",
	})
	if err != nil {
		return fmt.Errorf("listing seeded nodes: %w", err)
	}

	ruleList, err := clients.Dynamic.Resource(seed.RuleGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing rules: %w", err)
	}

	decoded := make([]eval.Rule, 0, len(ruleList.Items))
	for i := range ruleList.Items {
		rule, err := eval.RuleFromUnstructured(&ruleList.Items[i])
		if err != nil {
			return fmt.Errorf("decoding rule: %w", err)
		}

		decoded = append(decoded, rule)
	}

	if err := seeder.Evaluations(ctx, nodeList.Items, decoded); err != nil {
		return err
	}

	fmt.Printf("wrote %d NodeReadinessEvaluations\n", len(nodeList.Items))

	return nil
}

func runBench(ctx context.Context, args []string) error {
	set := flag.NewFlagSet("bench", flag.ExitOnError)
	cluster := bindClusterFlags(set)

	out := set.String("out", "", "write the report as JSON to this path")
	node := set.String("node", "", "node to drill into (defaults to the first seeded node)")
	namespace := set.String("metrics-namespace", "nrr-system", "namespace of the controller metrics service")
	service := set.String("metrics-service", "nrr-metrics-service", "name of the controller metrics service")
	port := set.String("metrics-port", "8080", "port of the controller metrics service")

	if err := set.Parse(args); err != nil {
		return err
	}

	clients, err := kube.New(cluster.kubeconfig, cluster.context)
	if err != nil {
		return err
	}

	report, err := bench.New(clients, *namespace, *service, *port).Run(ctx, *node)
	if err != nil {
		return err
	}

	printReport(report)

	if *out == "" {
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		return fmt.Errorf("creating results directory: %w", err)
	}

	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding report: %w", err)
	}

	if err := os.WriteFile(*out, append(encoded, '\n'), 0o644); err != nil {
		return fmt.Errorf("writing report: %w", err)
	}

	fmt.Printf("\nwrote %s\n", *out)

	return nil
}

func printReport(report *bench.Report) {
	fmt.Printf("fleet: %d nodes, %d rules, drill-down target %s\n\n",
		report.Nodes, report.Rules, report.TargetNode)

	writer := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(writer, "VIEW\tSTRATEGY\tSOURCE\tREQUESTS\tOBJECTS\tBYTES\tTIME")

	for _, measurement := range report.Measurements {
		fmt.Fprintf(writer, "%s\t%s\t%s\t%d\t%d\t%s\t%s\n",
			measurement.View,
			measurement.Strategy,
			measurement.Source,
			measurement.Requests,
			measurement.Objects,
			humanBytes(measurement.ResponseBytes),
			measurement.DurationHuman,
		)
	}

	writer.Flush()

	for _, measurement := range report.Measurements {
		if measurement.Note != "" {
			fmt.Printf("\n%-20s %s", measurement.Strategy, measurement.Note)
		}
	}

	fmt.Println()
}

// humanBytes keeps the results table readable without pulling in a dependency
// for four lines of arithmetic.
func humanBytes(bytes int64) string {
	const unit = 1024

	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}

	value := float64(bytes)
	units := []string{"KiB", "MiB", "GiB"}

	for _, suffix := range units {
		value /= unit
		if value < unit {
			return fmt.Sprintf("%.1f %s", value, suffix)
		}
	}

	return fmt.Sprintf("%.1f TiB", value/unit)
}

func runFlip(ctx context.Context, args []string) error {
	set := flag.NewFlagSet("flip", flag.ExitOnError)
	cluster := bindClusterFlags(set)

	ready := set.Bool("ready", true, "set conditions to satisfied (false sets them back to failing)")
	count := set.Int("count", 10, "how many seeded nodes to flip")

	if err := set.Parse(args); err != nil {
		return err
	}

	clients, err := kube.New(cluster.kubeconfig, cluster.context)
	if err != nil {
		return err
	}

	list, err := clients.Typed.CoreV1().Nodes().List(ctx, metav1.ListOptions{
		LabelSelector: seed.LabelManaged + "=true",
	})
	if err != nil {
		return fmt.Errorf("listing seeded nodes: %w", err)
	}

	names := make([]string, 0, *count)
	for i := range list.Items {
		if len(names) == *count {
			break
		}

		names = append(names, list.Items[i].Name)
	}

	if err := seed.New(clients).FlipConditions(ctx, names, *ready); err != nil {
		return err
	}

	state := "failing"
	if *ready {
		state = "satisfied"
	}

	fmt.Printf("set conditions to %s on %d nodes\n", state, len(names))

	return nil
}

func runClean(ctx context.Context, args []string) error {
	set := flag.NewFlagSet("clean", flag.ExitOnError)
	cluster := bindClusterFlags(set)

	if err := set.Parse(args); err != nil {
		return err
	}

	clients, err := kube.New(cluster.kubeconfig, cluster.context)
	if err != nil {
		return err
	}

	if err := seed.New(clients).Cleanup(ctx); err != nil {
		return err
	}

	fmt.Println("deleted everything labelled " + seed.LabelManaged)

	return nil
}
