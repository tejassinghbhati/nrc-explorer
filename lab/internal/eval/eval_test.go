package eval_test

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tejassinghbhati/nrc-explorer/lab/internal/eval"
)

// zoneRule gates on one custom condition and is scoped to a single zone.
func zoneRule() eval.Rule {
	return eval.Rule{
		Name: "cni-ready",
		UID:  "rule-uid-1",
		Spec: eval.RuleSpec{
			Conditions: []eval.ConditionRequirement{{
				Type:           "network.kubernetes.io/CNIReady",
				RequiredStatus: "True",
			}},
			EnforcementMode: "continuous",
			Taint: eval.Taint{
				Key:    "readiness.k8s.io/CNIReady",
				Value:  "pending",
				Effect: "NoSchedule",
			},
			NodeSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{"topology.kubernetes.io/zone": "us-central1-a"},
			},
		},
	}
}

// gatedNode sits in the rule's zone, carries its taint, and reports the gated
// condition as False.
func gatedNode() *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "node-a",
			Labels: map[string]string{"topology.kubernetes.io/zone": "us-central1-a"},
		},
		Spec: corev1.NodeSpec{
			Taints: []corev1.Taint{
				{Key: "readiness.k8s.io/CNIReady", Value: "pending", Effect: corev1.TaintEffectNoSchedule},
				{Key: "node.kubernetes.io/unreachable", Effect: corev1.TaintEffectNoSchedule},
			},
		},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{
				Type:    "network.kubernetes.io/CNIReady",
				Status:  corev1.ConditionFalse,
				Reason:  "CNINotReady",
				Message: "waiting for the CNI plugin",
			}},
		},
	}
}

func TestMatchesSelector(t *testing.T) {
	t.Run("nil selector matches every node", func(t *testing.T) {
		if !eval.MatchesSelector(gatedNode(), nil) {
			t.Fatal("expected a nil selector to match")
		}
	})

	t.Run("differing label value does not match", func(t *testing.T) {
		node := gatedNode()
		node.Labels["topology.kubernetes.io/zone"] = "us-central1-b"

		if eval.MatchesSelector(node, zoneRule().Spec.NodeSelector) {
			t.Fatal("expected a node in another zone not to match")
		}
	})

	t.Run("unknown operator does not widen the match", func(t *testing.T) {
		selector := &metav1.LabelSelector{
			MatchExpressions: []metav1.LabelSelectorRequirement{{
				Key:      "topology.kubernetes.io/zone",
				Operator: "GreaterThan",
				Values:   []string{"1"},
			}},
		}

		if eval.MatchesSelector(gatedNode(), selector) {
			t.Fatal("expected an unrecognised operator to be treated as a non-match")
		}
	})
}

func TestEvaluateConditions(t *testing.T) {
	t.Run("absent condition defaults to Unknown", func(t *testing.T) {
		node := gatedNode()
		node.Status.Conditions = nil

		results := eval.EvaluateConditions(node, zoneRule())
		if len(results) != 1 {
			t.Fatalf("expected 1 result, got %d", len(results))
		}

		if !results[0].Missing {
			t.Error("expected the condition to be reported as missing")
		}

		if results[0].Current != "Unknown" {
			t.Errorf("expected Unknown, got %q", results[0].Current)
		}
	})

	t.Run("configured defaultStatus is applied", func(t *testing.T) {
		node := gatedNode()
		node.Status.Conditions = nil

		rule := zoneRule()
		rule.Spec.Conditions[0].DefaultStatus = "True"

		results := eval.EvaluateConditions(node, rule)
		if !results[0].Satisfied {
			t.Error("expected the requirement to be satisfied by the default status")
		}
	})
}

func TestEvaluateNode(t *testing.T) {
	t.Run("taint means gated", func(t *testing.T) {
		evaluation := eval.EvaluateNode(gatedNode(), zoneRule())

		if evaluation.State != eval.StateGated {
			t.Fatalf("expected gated, got %q", evaluation.State)
		}

		if len(evaluation.UnsatisfiedConditions) != 1 {
			t.Fatalf("expected 1 blocking condition, got %d", len(evaluation.UnsatisfiedConditions))
		}

		if evaluation.UnsatisfiedConditions[0].Reason != "CNINotReady" {
			t.Errorf("expected the node's reason to be carried through, got %q",
				evaluation.UnsatisfiedConditions[0].Reason)
		}
	})

	t.Run("taint outranks the bootstrap annotation", func(t *testing.T) {
		node := gatedNode()
		node.Annotations = map[string]string{
			eval.BootstrapAnnotationPrefix + "rule-uid-1": "{}",
		}

		if state := eval.EvaluateNode(node, zoneRule()).State; state != eval.StateGated {
			t.Fatalf("expected gated, got %q", state)
		}
	})

	t.Run("annotation without a taint means bootstrap completed", func(t *testing.T) {
		node := gatedNode()
		node.Spec.Taints = nil
		node.Annotations = map[string]string{
			eval.BootstrapAnnotationPrefix + "rule-uid-1": "{}",
		}

		if state := eval.EvaluateNode(node, zoneRule()).State; state != eval.StateBootstrapCompleted {
			t.Fatalf("expected bootstrap-completed, got %q", state)
		}
	})
}

func TestJoin(t *testing.T) {
	inZone := gatedNode()

	released := gatedNode()
	released.Name = "node-b"
	released.Spec.Taints = nil
	released.Status.Conditions[0].Status = corev1.ConditionTrue

	otherZone := gatedNode()
	otherZone.Name = "node-c"
	otherZone.Labels["topology.kubernetes.io/zone"] = "us-central1-b"

	summaries, evaluations := eval.Join(
		[]corev1.Node{*inZone, *released, *otherZone},
		[]eval.Rule{zoneRule()},
	)

	if len(summaries) != 1 {
		t.Fatalf("expected 1 summary, got %d", len(summaries))
	}

	want := eval.Summary{Rule: "cni-ready", Matched: 2, Gated: 1, Satisfied: 1}
	if summaries[0] != want {
		t.Errorf("expected %+v, got %+v", want, summaries[0])
	}

	// The join must only produce evaluations for nodes the selector matched,
	// because a plugin renders one row per evaluation.
	if len(evaluations) != 2 {
		t.Errorf("expected 2 evaluations, got %d", len(evaluations))
	}
}
