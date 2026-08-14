export const nodeReadinessApiGroup = 'readiness.node.x-k8s.io';
export const nodeReadinessApiVersions = [`${nodeReadinessApiGroup}/v1alpha1`];

/**
 * Prefix every taint key managed by the node-readiness-controller must carry.
 *
 * The CRD enforces this with a CEL rule on `spec.taint.key`, which makes the
 * prefix a reliable way to recognise controller-managed taints on a Node
 * without cross-referencing every NodeReadinessRule spec.
 *
 * @see https://github.com/kubernetes-sigs/node-readiness-controller/blob/main/api/v1alpha1/nodereadinessrule_types.go
 */
export const nodeReadinessTaintPrefix = 'readiness.k8s.io/';

/**
 * Prefix of the Node annotation recording bootstrap completion for a rule.
 *
 * The full key is `readiness.k8s.io/bootstrap-completed-<ruleUID>`, and the
 * value is `{"rule-name":"<ruleName>"}`. Older controller versions used the
 * rule name rather than its UID as the suffix.
 *
 * @see https://github.com/kubernetes-sigs/node-readiness-controller/blob/main/internal/controller/helper.go
 */
export const bootstrapAnnotationPrefix = 'readiness.k8s.io/bootstrap-completed-';

/**
 * Event reasons the controller emits for taint and bootstrap transitions.
 *
 * @see https://github.com/kubernetes-sigs/node-readiness-controller/blob/main/internal/controller/
 */
export const nodeReadinessEventReasons = [
  'TaintAdded',
  'TaintRemoved',
  'TaintAdopted',
  'BootstrapCompleted',
] as const;
