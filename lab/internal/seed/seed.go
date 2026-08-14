// Package seed populates a cluster with the shape of fleet the plugin has to
// render: synthetic nodes carrying custom lifecycle conditions, and a set of
// NodeReadinessRules that gate them.
package seed

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/util/retry"

	"github.com/tejassinghbhati/nrc-explorer/lab/internal/kube"
)

// LabelManaged marks everything this package creates so cleanup never touches a
// node the lab did not make. Deleting real nodes on a shared cluster would be
// an expensive way to learn that lesson.
const LabelManaged = "nrc-explorer.dev/managed"

// NodePrefix is the name prefix for synthetic nodes.
const NodePrefix = "nrc-lab-node-"

// RulePrefix is the name prefix for rules the lab creates.
const RulePrefix = "nrc-lab-rule-"

// RuleGVR is the NodeReadinessRule resource.
var RuleGVR = schema.GroupVersionResource{
	Group:    "readiness.node.x-k8s.io",
	Version:  "v1alpha1",
	Resource: "nodereadinessrules",
}

// EvaluationGVR is the NodeReadinessEvaluation resource proposed in
// kubernetes-sigs/node-readiness-controller#345.
var EvaluationGVR = schema.GroupVersionResource{
	Group:    "readiness.node.x-k8s.io",
	Version:  "v1alpha1",
	Resource: "nodereadinessevaluations",
}

// conditionTypes are the custom node conditions the rules gate on. They are
// modelled on the examples shipped in the controller repo: an agent reports a
// condition on the node, and the rule holds the node until it flips.
var conditionTypes = []string{
	"network.kubernetes.io/CNIReady",
	"storage.kubernetes.io/CSIReady",
	"security.kubernetes.io/AgentReady",
	"observability.kubernetes.io/AgentReady",
	"node.kubernetes.io/DevicePluginReady",
}

// zones spread the synthetic fleet so selectors match overlapping subsets
// rather than either one node or all of them.
var zones = []string{"us-central1-a", "us-central1-b", "us-central1-c"}

// Seeder creates and removes the synthetic fleet.
type Seeder struct {
	clients *kube.Clients
}

// New returns a Seeder bound to a cluster.
func New(clients *kube.Clients) *Seeder { return &Seeder{clients: clients} }

// Rules creates the NodeReadinessRules, returning their names in creation
// order. Each rule gates on one condition and selects nodes by zone or tier, so
// the rules overlap the way real ones do.
func (s *Seeder) Rules(ctx context.Context, count int) ([]string, error) {
	names := make([]string, 0, count)

	for i := 0; i < count; i++ {
		name := fmt.Sprintf("%s%02d", RulePrefix, i)
		condition := conditionTypes[i%len(conditionTypes)]

		// Roughly a third of the rules cover the whole worker fleet and the rest
		// are scoped to a zone, which is what makes the client-side join do real
		// work: a client cannot know which nodes a rule covers without
		// evaluating the selector against every node.
		//
		// Even the fleet-wide rules are pinned to the worker role rather than
		// left empty, so a lab run on kind never taints the control plane out
		// from under the controller it is measuring.
		selector := map[string]any{
			"matchLabels": map[string]any{
				"node-role.kubernetes.io/worker": "",
			},
		}

		if i%3 != 0 {
			selector = map[string]any{
				"matchLabels": map[string]any{
					"topology.kubernetes.io/zone": zones[i%len(zones)],
				},
			}
		}

		mode := "continuous"
		if i%2 == 0 {
			mode = "bootstrap-only"
		}

		rule := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": RuleGVR.Group + "/" + RuleGVR.Version,
			"kind":       "NodeReadinessRule",
			"metadata": map[string]any{
				"name":   name,
				"labels": map[string]any{LabelManaged: "true"},
			},
			"spec": map[string]any{
				"conditions": []any{
					map[string]any{
						"type":           condition,
						"requiredStatus": "True",
						"defaultStatus":  "Unknown",
					},
				},
				"enforcementMode": mode,
				"taint": map[string]any{
					// The rule index is part of the key so that no two rules
					// ever manage the same taint. Sharing a key across rules
					// makes taint ownership ambiguous, and any question about
					// which rule applied or adopted a taint stops being
					// answerable from the events alone.
					"key":    fmt.Sprintf("readiness.k8s.io/%s-%02d", shortName(condition), i),
					"value":  "pending",
					"effect": "NoSchedule",
				},
				"nodeSelector": selector,
			},
		}}

		if _, err := s.clients.Dynamic.Resource(RuleGVR).Create(ctx, rule, metav1.CreateOptions{}); err != nil {
			if !apierrors.IsAlreadyExists(err) {
				return nil, fmt.Errorf("creating rule %s: %w", name, err)
			}
		}

		names = append(names, name)
	}

	return names, nil
}

// Nodes creates count synthetic nodes and writes their conditions, with
// readyFraction of them satisfying every condition so that a rendered view has a
// realistic mix rather than everything red.
//
// The nodes have no kubelet behind them, so the node lifecycle controller will
// eventually mark them unreachable. That does not disturb what is being
// measured here: the custom conditions the rules gate on are written by this
// lab and are never touched by any other controller.
func (s *Seeder) Nodes(ctx context.Context, count int, readyFraction float64) error {
	readyCutoff := int(float64(count) * readyFraction)

	for i := 0; i < count; i++ {
		name := fmt.Sprintf("%s%04d", NodePrefix, i)
		zone := zones[i%len(zones)]

		tier := "general"
		if i%4 == 0 {
			tier = "gpu"
		}

		node := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name: name,
				Labels: map[string]string{
					LabelManaged:                          "true",
					"topology.kubernetes.io/zone":         zone,
					"node.kubernetes.io/instance-type":    tier,
					"kubernetes.io/os":                    "linux",
					"kubernetes.io/arch":                  "amd64",
					"kubernetes.io/hostname":              name,
					"node-role.kubernetes.io/worker":      "",
				},
			},
		}

		if _, err := s.clients.Typed.CoreV1().Nodes().Create(ctx, node, metav1.CreateOptions{}); err != nil {
			if !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("creating node %s: %w", name, err)
			}
		}

		if err := s.writeStatus(ctx, name, i < readyCutoff); err != nil {
			return err
		}
	}

	return nil
}

// writeStatus sets a node's conditions, retrying on conflict.
//
// The controller is watching these nodes and adds taints in response to what is
// written here, so a plain read-modify-write races with it and loses often
// enough to break a large seed halfway through.
func (s *Seeder) writeStatus(ctx context.Context, name string, ready bool) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		node, err := s.clients.Typed.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}

		node.Status = nodeStatus(ready)

		_, err = s.clients.Typed.CoreV1().Nodes().UpdateStatus(ctx, node, metav1.UpdateOptions{})

		return err
	})
	if err != nil {
		return fmt.Errorf("writing status for node %s: %w", name, err)
	}

	return nil
}

// nodeStatus builds a node status carrying both the standard conditions and the
// custom ones the rules gate on.
//
// Capacity and allocatable are filled in because a node view renders them, and
// an empty status would make the measured payload smaller than a real one.
func nodeStatus(ready bool) corev1.NodeStatus {
	now := metav1.NewTime(time.Now())

	conditions := []corev1.NodeCondition{{
		Type:               corev1.NodeReady,
		Status:             corev1.ConditionTrue,
		Reason:             "KubeletReady",
		Message:            "kubelet is posting ready status",
		LastHeartbeatTime:  now,
		LastTransitionTime: now,
	}}

	for _, conditionType := range conditionTypes {
		status := corev1.ConditionFalse
		reason := "AgentNotReady"
		message := "waiting for the node agent to report readiness"

		if ready {
			status = corev1.ConditionTrue
			reason = "AgentReady"
			message = "node agent reported readiness"
		}

		conditions = append(conditions, corev1.NodeCondition{
			Type:               corev1.NodeConditionType(conditionType),
			Status:             status,
			Reason:             reason,
			Message:            message,
			LastHeartbeatTime:  now,
			LastTransitionTime: now,
		})
	}

	resources := corev1.ResourceList{
		corev1.ResourceCPU:    resource.MustParse("8"),
		corev1.ResourceMemory: resource.MustParse("32Gi"),
		corev1.ResourcePods:   resource.MustParse("110"),
	}

	return corev1.NodeStatus{
		Conditions:  conditions,
		Capacity:    resources,
		Allocatable: resources,
		NodeInfo: corev1.NodeSystemInfo{
			KubeletVersion:          "v1.34.0",
			OperatingSystem:         "linux",
			Architecture:            "amd64",
			ContainerRuntimeVersion: "containerd://2.1.0",
			OSImage:                 "Debian GNU/Linux 12 (bookworm)",
			KernelVersion:           "6.6.0-nrc-lab",
		},
	}
}

// FlipConditions sets every custom condition on the named nodes to the given
// status, which is how the lab drives a node from gated to released and back
// while a plugin view is open.
func (s *Seeder) FlipConditions(ctx context.Context, names []string, ready bool) error {
	for _, name := range names {
		if err := s.writeStatus(ctx, name, ready); err != nil {
			return err
		}
	}

	return nil
}

// Cleanup deletes everything the lab created, matched by its managed label.
func (s *Seeder) Cleanup(ctx context.Context) error {
	selector := metav1.ListOptions{LabelSelector: LabelManaged + "=true"}

	if err := s.clients.Typed.CoreV1().Nodes().DeleteCollection(ctx, metav1.DeleteOptions{}, selector); err != nil {
		return fmt.Errorf("deleting nodes: %w", err)
	}

	if err := s.clients.Dynamic.Resource(RuleGVR).DeleteCollection(ctx, metav1.DeleteOptions{}, selector); err != nil {
		return fmt.Errorf("deleting rules: %w", err)
	}

	err := s.clients.Dynamic.Resource(EvaluationGVR).DeleteCollection(ctx, metav1.DeleteOptions{}, selector)
	if err != nil && !apierrors.IsNotFound(err) && !meta.IsNoMatchError(err) {
		return fmt.Errorf("deleting evaluations: %w", err)
	}

	return nil
}

// shortName turns a fully qualified condition type into a taint key suffix.
func shortName(conditionType string) string {
	for i := len(conditionType) - 1; i >= 0; i-- {
		if conditionType[i] == '/' {
			return conditionType[i+1:]
		}
	}

	return conditionType
}
