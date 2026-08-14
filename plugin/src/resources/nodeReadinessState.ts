import {
  ConditionRequirement,
  ConditionStatus,
  NodeReadinessRuleSpec,
  NodeReadinessTaint,
} from './nodeReadinessRule';
import { bootstrapAnnotationPrefix, nodeReadinessTaintPrefix } from '../utils/nodeReadinessApi';

/**
 * Minimal shape of a Kubernetes Node used by the derivation functions below.
 *
 * These functions deliberately take plain objects rather than Headlamp's `Node`
 * class so they stay pure and directly unit-testable.
 */
export interface NodeLike {
  metadata: {
    name: string;
    labels?: Record<string, string>;
    annotations?: Record<string, string>;
  };
  spec?: {
    taints?: NodeReadinessTaint[];
  };
  status?: {
    conditions?: {
      type: string;
      status: string;
      reason?: string;
      message?: string;
    }[];
  };
}

/** Minimal shape of a NodeReadinessRule used by the derivation functions. */
export interface RuleLike {
  metadata: {
    name: string;
    uid?: string;
  };
  spec?: NodeReadinessRuleSpec;
}

/**
 * State of a single Node with respect to a single rule.
 *
 * - `gated`: the rule's taint is currently on the Node, so scheduling is blocked.
 * - `bootstrap-completed`: the Node carries the rule's bootstrap annotation and
 *   is no longer re-evaluated by a `bootstrap-only` rule.
 * - `satisfied`: every condition the rule requires is met and no taint is present.
 */
export type NodeRuleState = 'gated' | 'bootstrap-completed' | 'satisfied';

/** Result of evaluating one condition requirement against a Node. */
export interface ConditionEvaluation {
  /** Node condition type the rule requires. */
  type: string;
  /** Status the rule requires. */
  requiredStatus: ConditionStatus;
  /** Status currently reported, or the default when the condition is absent. */
  currentStatus: ConditionStatus;
  /** True when the Node does not report this condition at all. */
  missing: boolean;
  /** Reason reported alongside the Node condition, when present. */
  reason?: string;
  /** Message reported alongside the Node condition, when present. */
  message?: string;
  /** Whether the requirement is met. */
  satisfied: boolean;
}

/** Full evaluation of one Node against one rule. */
export interface NodeRuleEvaluation {
  nodeName: string;
  state: NodeRuleState;
  conditions: ConditionEvaluation[];
  /** Conditions currently blocking the Node, empty when the rule is satisfied. */
  unsatisfiedConditions: ConditionEvaluation[];
  /** The rule's taint as it currently exists on the Node, when present. */
  taint?: NodeReadinessTaint;
  /** Whether the Node carries this rule's bootstrap-completion annotation. */
  bootstrapCompleted: boolean;
}

/** Aggregate counts for a rule across every Node it matches. */
export interface RuleSummary {
  matched: number;
  gated: number;
  bootstrapCompleted: number;
  satisfied: number;
}

/**
 * Whether a Node's labels satisfy a rule's `nodeSelector`.
 *
 * An empty or absent selector matches every Node, mirroring Kubernetes
 * `LabelSelector` semantics.
 *
 * @see https://kubernetes.io/docs/concepts/overview/working-with-objects/labels/#label-selectors
 */
export function nodeMatchesSelector(
  node: NodeLike,
  selector: NodeReadinessRuleSpec['nodeSelector']
): boolean {
  const labels = node.metadata.labels ?? {};
  const matchLabels = selector?.matchLabels ?? {};
  const matchExpressions = selector?.matchExpressions ?? [];

  for (const [key, value] of Object.entries(matchLabels)) {
    if (labels[key] !== value) {
      return false;
    }
  }

  for (const expression of matchExpressions) {
    const present = Object.prototype.hasOwnProperty.call(labels, expression.key);
    const value = labels[expression.key];
    const values = expression.values ?? [];

    switch (expression.operator) {
      case 'In':
        if (!present || !values.includes(value)) {
          return false;
        }
        break;
      case 'NotIn':
        if (present && values.includes(value)) {
          return false;
        }
        break;
      case 'Exists':
        if (!present) {
          return false;
        }
        break;
      case 'DoesNotExist':
        if (present) {
          return false;
        }
        break;
      default:
        // An operator the plugin does not understand should not silently widen
        // the match, so treat it as a non-match.
        return false;
    }
  }

  return true;
}

/**
 * Every taint on a Node that the node-readiness-controller manages.
 *
 * Recognised by the `readiness.k8s.io/` key prefix, which the CRD enforces on
 * `spec.taint.key`, so this does not require cross-referencing rule specs.
 */
export function nodeReadinessTaints(node: NodeLike): NodeReadinessTaint[] {
  return (node.spec?.taints ?? []).filter(taint =>
    taint.key?.startsWith(nodeReadinessTaintPrefix)
  );
}

/**
 * The taint belonging to a specific rule, when it is currently on the Node.
 *
 * Matched on key and effect, mirroring the controller's own taint comparison.
 */
export function findRuleTaint(node: NodeLike, rule: RuleLike): NodeReadinessTaint | undefined {
  const ruleTaint = rule.spec?.taint;

  if (!ruleTaint?.key) {
    return undefined;
  }

  return (node.spec?.taints ?? []).find(
    taint => taint.key === ruleTaint.key && taint.effect === ruleTaint.effect
  );
}

/**
 * Whether a Node has completed bootstrap for a rule.
 *
 * The controller writes `readiness.k8s.io/bootstrap-completed-<ruleUID>`, and
 * older versions wrote the rule name instead of its UID, so both are checked.
 */
export function hasBootstrapCompleted(node: NodeLike, rule: RuleLike): boolean {
  const annotations = node.metadata.annotations ?? {};
  const uidKey = rule.metadata.uid
    ? `${bootstrapAnnotationPrefix}${rule.metadata.uid}`
    : undefined;
  const legacyKey = `${bootstrapAnnotationPrefix}${rule.metadata.name}`;

  return (
    (uidKey !== undefined && annotations[uidKey] !== undefined) ||
    annotations[legacyKey] !== undefined
  );
}

/**
 * Evaluate a rule's condition requirements against a Node's reported conditions.
 *
 * A requirement whose condition is absent from the Node is evaluated against
 * `defaultStatus`, defaulting to `Unknown` exactly as the controller does.
 */
export function evaluateConditions(node: NodeLike, rule: RuleLike): ConditionEvaluation[] {
  const nodeConditions = node.status?.conditions ?? [];

  return (rule.spec?.conditions ?? []).map((requirement: ConditionRequirement) => {
    const reported = nodeConditions.find(condition => condition.type === requirement.type);
    const missing = reported === undefined;
    const currentStatus = (
      missing ? requirement.defaultStatus ?? 'Unknown' : reported.status
    ) as ConditionStatus;

    return {
      type: requirement.type,
      requiredStatus: requirement.requiredStatus,
      currentStatus,
      missing,
      reason: reported?.reason,
      message: reported?.message,
      satisfied: currentStatus === requirement.requiredStatus,
    };
  });
}

/**
 * Derive a Node's full state for a rule from the Node object alone.
 *
 * Taints and annotations on the Node are the ground truth here rather than
 * `NodeReadinessRule.status`, whose per-node fields are being removed.
 *
 * @see https://github.com/kubernetes-sigs/node-readiness-controller/issues/111
 */
export function evaluateNodeAgainstRule(node: NodeLike, rule: RuleLike): NodeRuleEvaluation {
  const conditions = evaluateConditions(node, rule);
  const taint = findRuleTaint(node, rule);
  const bootstrapCompleted = hasBootstrapCompleted(node, rule);

  // The taint is what actually blocks scheduling, so its presence outranks both
  // the annotation and the condition results when reporting state.
  let state: NodeRuleState = 'satisfied';

  if (taint !== undefined) {
    state = 'gated';
  } else if (bootstrapCompleted) {
    state = 'bootstrap-completed';
  }

  return {
    nodeName: node.metadata.name,
    state,
    conditions,
    unsatisfiedConditions: conditions.filter(condition => !condition.satisfied),
    taint,
    bootstrapCompleted,
  };
}

/** Evaluate every Node a rule matches. */
export function evaluateRule(nodes: NodeLike[], rule: RuleLike): NodeRuleEvaluation[] {
  return nodes
    .filter(node => nodeMatchesSelector(node, rule.spec?.nodeSelector))
    .map(node => evaluateNodeAgainstRule(node, rule));
}

/** Aggregate a rule's per-node evaluations into cluster-level counts. */
export function summarizeRule(nodes: NodeLike[], rule: RuleLike): RuleSummary {
  const evaluations = evaluateRule(nodes, rule);

  return {
    matched: evaluations.length,
    gated: evaluations.filter(evaluation => evaluation.state === 'gated').length,
    bootstrapCompleted: evaluations.filter(evaluation => evaluation.state === 'bootstrap-completed')
      .length,
    satisfied: evaluations.filter(evaluation => evaluation.state === 'satisfied').length,
  };
}

/** Every rule that applies to a Node, paired with that Node's evaluation. */
export function evaluateNode(
  node: NodeLike,
  rules: RuleLike[]
): { rule: RuleLike; evaluation: NodeRuleEvaluation }[] {
  return rules
    .filter(rule => nodeMatchesSelector(node, rule.spec?.nodeSelector))
    .map(rule => ({ rule, evaluation: evaluateNodeAgainstRule(node, rule) }));
}
