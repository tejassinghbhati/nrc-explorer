// Package eval mirrors, in Go, the derivation a Headlamp plugin has to perform
// when it reconstructs per-node readiness state from Nodes and rules alone.
//
// The point of duplicating it here is measurement rather than reuse: the bench
// needs to do the same work the browser would do, so that the reported cost of
// the client-side join is the real cost and not just the cost of listing.
package eval

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

const (
	// TaintPrefix is the key prefix the CRD enforces on spec.taint.key, which
	// lets a client recognise controller-managed taints without cross
	// referencing every rule.
	TaintPrefix = "readiness.k8s.io/"

	// BootstrapAnnotationPrefix is written by the controller once a
	// bootstrap-only rule has released a node.
	BootstrapAnnotationPrefix = "readiness.k8s.io/bootstrap-completed-"
)

// ConditionRequirement is one condition a rule demands of a node.
type ConditionRequirement struct {
	Type           string `json:"type"`
	RequiredStatus string `json:"requiredStatus"`
	DefaultStatus  string `json:"defaultStatus,omitempty"`
}

// Taint is the taint a rule manages on the nodes it gates.
type Taint struct {
	Key    string `json:"key"`
	Value  string `json:"value,omitempty"`
	Effect string `json:"effect"`
}

// RuleSpec is the part of NodeReadinessRule.spec a read-only client needs.
type RuleSpec struct {
	Conditions      []ConditionRequirement `json:"conditions"`
	EnforcementMode string                 `json:"enforcementMode"`
	Taint           Taint                  `json:"taint"`
	NodeSelector    *metav1.LabelSelector  `json:"nodeSelector,omitempty"`
	DryRun          bool                   `json:"dryRun,omitempty"`
}

// Rule is a NodeReadinessRule reduced to what the derivation reads.
type Rule struct {
	Name string
	UID  string
	Spec RuleSpec
}

// RuleFromUnstructured decodes a rule returned by the dynamic client.
func RuleFromUnstructured(obj *unstructured.Unstructured) (Rule, error) {
	var wrapper struct {
		Spec RuleSpec `json:"spec"`
	}

	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &wrapper); err != nil {
		return Rule{}, err
	}

	return Rule{Name: obj.GetName(), UID: string(obj.GetUID()), Spec: wrapper.Spec}, nil
}

// State is where a node stands with respect to a single rule.
type State string

const (
	// StateGated means the rule's taint is on the node right now, so the node
	// is not accepting workloads because of this rule.
	StateGated State = "gated"

	// StateBootstrapCompleted means a bootstrap-only rule has released the node
	// and stopped re-evaluating it.
	StateBootstrapCompleted State = "bootstrap-completed"

	// StateSatisfied means the rule matches the node and is not gating it.
	StateSatisfied State = "satisfied"
)

// ConditionResult is one requirement checked against what a node reports.
type ConditionResult struct {
	Type          string
	Required      string
	Current       string
	Missing       bool
	Reason        string
	Message       string
	Satisfied     bool
}

// NodeRuleEvaluation is the full answer for one node and one rule, which is
// what a node detail view renders per row.
type NodeRuleEvaluation struct {
	Node                   string
	Rule                   string
	State                  State
	Conditions             []ConditionResult
	UnsatisfiedConditions  []ConditionResult
	Taint                  *corev1.Taint
	BootstrapCompleted     bool
}

// MatchesSelector reports whether a node's labels satisfy a rule's selector,
// with an absent selector matching every node as LabelSelector semantics
// require.
func MatchesSelector(node *corev1.Node, selector *metav1.LabelSelector) bool {
	if selector == nil {
		return true
	}

	labels := node.GetLabels()

	for key, want := range selector.MatchLabels {
		if labels[key] != want {
			return false
		}
	}

	for _, expr := range selector.MatchExpressions {
		value, present := labels[expr.Key]

		switch expr.Operator {
		case metav1.LabelSelectorOpIn:
			if !present || !contains(expr.Values, value) {
				return false
			}
		case metav1.LabelSelectorOpNotIn:
			if present && contains(expr.Values, value) {
				return false
			}
		case metav1.LabelSelectorOpExists:
			if !present {
				return false
			}
		case metav1.LabelSelectorOpDoesNotExist:
			if present {
				return false
			}
		default:
			// An unknown operator must not silently widen the match.
			return false
		}
	}

	return true
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}

	return false
}

// EvaluateConditions checks a rule's requirements against a node's reported
// conditions, substituting defaultStatus (or Unknown) where the node does not
// report the condition at all, exactly as the controller does.
func EvaluateConditions(node *corev1.Node, rule Rule) []ConditionResult {
	results := make([]ConditionResult, 0, len(rule.Spec.Conditions))

	for _, requirement := range rule.Spec.Conditions {
		result := ConditionResult{
			Type:     requirement.Type,
			Required: requirement.RequiredStatus,
			Missing:  true,
			Current:  defaultedStatus(requirement.DefaultStatus),
		}

		for i := range node.Status.Conditions {
			reported := &node.Status.Conditions[i]
			if string(reported.Type) != requirement.Type {
				continue
			}

			result.Missing = false
			result.Current = string(reported.Status)
			result.Reason = reported.Reason
			result.Message = reported.Message

			break
		}

		result.Satisfied = result.Current == requirement.RequiredStatus
		results = append(results, result)
	}

	return results
}

func defaultedStatus(configured string) string {
	if configured == "" {
		return string(corev1.ConditionUnknown)
	}

	return configured
}

// RuleTaint returns the rule's taint as it currently sits on the node, matching
// on key and effect the way the controller compares taints.
func RuleTaint(node *corev1.Node, rule Rule) *corev1.Taint {
	if rule.Spec.Taint.Key == "" {
		return nil
	}

	for i := range node.Spec.Taints {
		taint := &node.Spec.Taints[i]
		if taint.Key == rule.Spec.Taint.Key && string(taint.Effect) == rule.Spec.Taint.Effect {
			return taint
		}
	}

	return nil
}

// BootstrapCompleted reports whether the node carries the rule's bootstrap
// completion annotation.
func BootstrapCompleted(node *corev1.Node, rule Rule) bool {
	annotations := node.GetAnnotations()
	if annotations == nil {
		return false
	}

	if rule.UID != "" {
		if _, ok := annotations[BootstrapAnnotationPrefix+rule.UID]; ok {
			return true
		}
	}

	_, ok := annotations[BootstrapAnnotationPrefix+rule.Name]

	return ok
}

// EvaluateNode derives a node's state for one rule from the node object alone.
//
// The taint is what actually blocks scheduling, so its presence outranks both
// the annotation and the condition results when reporting state.
func EvaluateNode(node *corev1.Node, rule Rule) NodeRuleEvaluation {
	conditions := EvaluateConditions(node, rule)
	taint := RuleTaint(node, rule)
	bootstrapped := BootstrapCompleted(node, rule)

	state := StateSatisfied
	switch {
	case taint != nil:
		state = StateGated
	case bootstrapped:
		state = StateBootstrapCompleted
	}

	unsatisfied := make([]ConditionResult, 0, len(conditions))
	for _, condition := range conditions {
		if !condition.Satisfied {
			unsatisfied = append(unsatisfied, condition)
		}
	}

	return NodeRuleEvaluation{
		Node:                  node.Name,
		Rule:                  rule.Name,
		State:                 state,
		Conditions:            conditions,
		UnsatisfiedConditions: unsatisfied,
		Taint:                 taint,
		BootstrapCompleted:    bootstrapped,
	}
}

// Summary is the per-rule rollup a cluster-level view shows.
type Summary struct {
	Rule               string
	Matched            int
	Gated              int
	BootstrapCompleted int
	Satisfied          int
}

// Join performs the whole client-side derivation for every rule against every
// node, which is the work a plugin does when it has no per-node object to read.
func Join(nodes []corev1.Node, rules []Rule) ([]Summary, []NodeRuleEvaluation) {
	summaries := make([]Summary, 0, len(rules))
	evaluations := make([]NodeRuleEvaluation, 0, len(nodes))

	for _, rule := range rules {
		summary := Summary{Rule: rule.Name}

		for i := range nodes {
			node := &nodes[i]
			if !MatchesSelector(node, rule.Spec.NodeSelector) {
				continue
			}

			summary.Matched++
			evaluation := EvaluateNode(node, rule)
			evaluations = append(evaluations, evaluation)

			switch evaluation.State {
			case StateGated:
				summary.Gated++
			case StateBootstrapCompleted:
				summary.BootstrapCompleted++
			case StateSatisfied:
				summary.Satisfied++
			}
		}

		summaries = append(summaries, summary)
	}

	return summaries, evaluations
}
