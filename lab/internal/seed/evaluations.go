package seed

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/tejassinghbhati/nrc-explorer/lab/internal/eval"
)

// Evaluations writes one NodeReadinessEvaluation per node, shaped exactly like
// the CRD proposed in kubernetes-sigs/node-readiness-controller#345.
//
// The controller half of that PR is still a draft, so nothing populates these
// objects on a real cluster yet. Writing them here is what makes the per-node
// datasource measurable now: the payload a plugin would fetch is decided by the
// schema and by how many rules apply to a node, neither of which depends on who
// wrote the object.
func (s *Seeder) Evaluations(ctx context.Context, nodes []corev1.Node, rules []eval.Rule) error {
	for i := range nodes {
		node := &nodes[i]

		object, err := evaluationFor(node, rules)
		if err != nil {
			return err
		}

		client := s.clients.Dynamic.Resource(EvaluationGVR)

		created, err := client.Create(ctx, object, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			existing, getErr := client.Get(ctx, node.Name, metav1.GetOptions{})
			if getErr != nil {
				return fmt.Errorf("getting evaluation %s: %w", node.Name, getErr)
			}

			object.SetResourceVersion(existing.GetResourceVersion())

			created, err = client.Update(ctx, object, metav1.UpdateOptions{})
		}

		if err != nil {
			return fmt.Errorf("creating evaluation %s: %w", node.Name, err)
		}

		// status is a subresource, so the spec write above dropped it.
		status, found, err := unstructured.NestedMap(object.Object, "status")
		if err != nil || !found {
			return fmt.Errorf("building status for evaluation %s: %w", node.Name, err)
		}

		if err := unstructured.SetNestedMap(created.Object, status, "status"); err != nil {
			return fmt.Errorf("setting status for evaluation %s: %w", node.Name, err)
		}

		if _, err := client.UpdateStatus(ctx, created, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("writing status for evaluation %s: %w", node.Name, err)
		}
	}

	return nil
}

// evaluationFor folds every applicable rule for one node into a single object,
// which is the whole point of the proposed CRD.
func evaluationFor(node *corev1.Node, rules []eval.Rule) (*unstructured.Unstructured, error) {
	now := time.Now().UTC().Format(time.RFC3339)

	entries := make([]any, 0, len(rules))
	matched, unmatched, activeTaints := 0, 0, 0

	for _, rule := range rules {
		if !eval.MatchesSelector(node, rule.Spec.NodeSelector) {
			unmatched++

			continue
		}

		matched++
		evaluation := eval.EvaluateNode(node, rule)

		ruleStatus := "Matched"
		taintStatus := "Absent"
		reason := "ConditionsSatisfied"
		message := "all required conditions are satisfied"

		if evaluation.State == eval.StateGated {
			taintStatus = "Present"
			activeTaints++
			reason = "ConditionsNotSatisfied"
			message = fmt.Sprintf("%d of %d required conditions are not satisfied",
				len(evaluation.UnsatisfiedConditions), len(evaluation.Conditions))
		}

		// Field names follow ConditionEvaluationResult in #345 exactly. Anything
		// else would be pruned by the structural schema and would quietly
		// shrink the payload being measured.
		conditions := make([]any, 0, len(evaluation.Conditions))
		for _, condition := range evaluation.Conditions {
			conditions = append(conditions, map[string]any{
				"type":           condition.Type,
				"requiredStatus": condition.Required,
				"currentStatus":  condition.Current,
				"defaultStatus":  "Unknown",
			})
		}

		entry := map[string]any{
			"ruleRef": map[string]any{
				"name": rule.Name,
				"uid":  rule.UID,
			},
			"ruleStatus":          ruleStatus,
			"taintStatus":         taintStatus,
			"reason":              reason,
			"message":             message,
			"readinessConditions": conditions,
			"lastEvaluationTime":  now,
			"firstEvaluatedAt":    now,
		}

		if taintStatus == "Present" {
			entry["taintObservedAt"] = now
			entry["taintAddedAt"] = now
		} else {
			entry["taintRemovedAt"] = now
		}

		entries = append(entries, entry)
	}

	state := "Ready"
	if activeTaints > 0 {
		state = "NotReady"
	}

	object := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": EvaluationGVR.Group + "/" + EvaluationGVR.Version,
		"kind":       "NodeReadinessEvaluation",
		"metadata": map[string]any{
			"name":   node.Name,
			"labels": map[string]any{LabelManaged: "true"},
		},
		"spec": map[string]any{
			"nodeName": node.Name,
		},
		"status": map[string]any{
			"state": state,
			"summary": map[string]any{
				"matchedRules":   int64(matched),
				"unmatchedRules": int64(unmatched),
				"activeTaints":   int64(activeTaints),
				"errors":         int64(0),
			},
			"rules": entries,
			"conditions": []any{
				map[string]any{
					"type":               "Evaluated",
					"status":             "True",
					"reason":             "EvaluationSucceeded",
					"message":            "all applicable rules were evaluated",
					"lastTransitionTime": now,
					"observedGeneration": int64(1),
				},
				map[string]any{
					"type":               "Ready",
					"status":             boolStatus(activeTaints == 0),
					"reason":             readyReason(activeTaints == 0),
					"message":            readyMessage(activeTaints),
					"lastTransitionTime": now,
					"observedGeneration": int64(1),
				},
			},
		},
	}}

	return object, nil
}

func boolStatus(ready bool) string {
	if ready {
		return "True"
	}

	return "False"
}

func readyReason(ready bool) string {
	if ready {
		return "AllRulesSatisfied"
	}

	return "RulesGating"
}

func readyMessage(activeTaints int) string {
	if activeTaints == 0 {
		return "node satisfies every applicable readiness rule"
	}

	return fmt.Sprintf("%d readiness taints are gating this node", activeTaints)
}
