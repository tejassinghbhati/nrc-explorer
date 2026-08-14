import { KubeObject, KubeObjectInterface } from '@kinvolk/headlamp-plugin/lib/k8s/cluster';
import { nodeReadinessApiVersions } from '../utils/nodeReadinessApi';
import { nodeReadinessRoutePaths } from '../utils/nodeReadinessRoutes';

const NRC_REPO = 'https://github.com/kubernetes-sigs/node-readiness-controller';

export const NODE_READINESS_RULE_API_DOCS = `${NRC_REPO}/blob/main/api/v1alpha1/nodereadinessrule_types.go`;

/**
 * Standard Kubernetes condition status value.
 *
 * @see https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.30/#condition-v1-meta
 */
export type ConditionStatus = 'True' | 'False' | 'Unknown';

/**
 * How the controller maintains the desired state for a rule.
 *
 * `bootstrap-only` gates a Node once during initial setup and then stops
 * re-evaluating it; `continuous` keeps enforcing for the object's lifetime.
 *
 * @see {@link NODE_READINESS_RULE_API_DOCS}
 */
export type EnforcementMode = 'bootstrap-only' | 'continuous';

/**
 * Taint managed on Nodes that match a rule.
 *
 * The key is CEL-validated to start with `readiness.k8s.io/`.
 *
 * @see https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.30/#taint-v1-core
 */
export interface NodeReadinessTaint {
  /** Taint key, always prefixed with `readiness.k8s.io/`. */
  key: string;
  /** Optional taint value, at most 63 characters. */
  value?: string;
  /** One of `NoSchedule`, `PreferNoSchedule`, or `NoExecute`. */
  effect: string;
  /** Time the taint was added, when reported by the API. */
  timeAdded?: string;
}

/**
 * A Node condition and the status it must report for the rule to be satisfied.
 *
 * @see {@link NODE_READINESS_RULE_API_DOCS}
 */
export interface ConditionRequirement {
  /** Node condition type, for example `NetworkReady`. */
  type: string;
  /** Status the condition must report. All requirements must be met. */
  requiredStatus: ConditionStatus;
  /**
   * Status assumed when the condition is absent from the Node.
   *
   * When omitted the controller applies `Unknown` at evaluation time, so read
   * this through {@link NodeReadinessRule.effectiveDefaultStatus} rather than
   * directly.
   */
  defaultStatus?: ConditionStatus;
}

/**
 * Desired state of a NodeReadinessRule.
 *
 * @see {@link NODE_READINESS_RULE_API_DOCS}
 */
export interface NodeReadinessRuleSpec {
  /** Conditions that must all be satisfied before the taint is removed. */
  conditions: ConditionRequirement[];
  /** Whether the rule gates only at bootstrap or continuously. */
  enforcementMode: EnforcementMode;
  /** Taint applied to matching Nodes until every condition is satisfied. */
  taint: NodeReadinessTaint;
  /** Label selector limiting the rule to a subset of Nodes. */
  nodeSelector?: {
    matchLabels?: Record<string, string>;
    matchExpressions?: {
      key: string;
      operator: string;
      values?: string[];
    }[];
  };
  /** When true the controller logs intended changes without applying them. */
  dryRun?: boolean;
}

/**
 * Summary of what a dry-run rule would do if it were enforced.
 *
 * @see {@link NODE_READINESS_RULE_API_DOCS}
 */
export interface DryRunResults {
  affectedNodes?: number;
  taintsToAdd?: number;
  taintsToRemove?: number;
  riskyOperations?: number;
  summary?: string;
}

/**
 * Observed state of a NodeReadinessRule.
 *
 * Note that `appliedNodes`, `failedNodes`, and `nodeEvaluations` are slated for
 * removal from this status, so this plugin derives per-node state from Node
 * taints and annotations instead of reading them.
 *
 * @see https://github.com/kubernetes-sigs/node-readiness-controller/issues/111
 * @see https://github.com/kubernetes-sigs/node-readiness-controller/issues/89
 */
export interface NodeReadinessRuleStatus {
  /** Generation of the rule most recently observed by the controller. */
  observedGeneration?: number;
  /** Impact summary reported for rules running with `spec.dryRun` enabled. */
  dryRunResults?: DryRunResults;
}

/**
 * NodeReadinessRule object as returned by the API server.
 *
 * @see {@link NODE_READINESS_RULE_API_DOCS}
 */
export interface KubeNodeReadinessRule extends KubeObjectInterface {
  metadata: KubeObjectInterface['metadata'];
  spec?: NodeReadinessRuleSpec;
  status?: NodeReadinessRuleStatus;
}

export class NodeReadinessRule extends KubeObject<KubeNodeReadinessRule> {
  static kind = 'NodeReadinessRule';
  static apiName = 'nodereadinessrules';
  static apiVersion = nodeReadinessApiVersions;
  static isNamespaced = false;

  static get detailsRoute() {
    return nodeReadinessRoutePaths.ruleDetail;
  }

  get spec(): NodeReadinessRuleSpec {
    return this.jsonData.spec ?? ({} as NodeReadinessRuleSpec);
  }

  get status(): NodeReadinessRuleStatus {
    return this.jsonData.status ?? {};
  }

  get conditions(): ConditionRequirement[] {
    return this.spec.conditions ?? [];
  }

  get enforcementMode(): EnforcementMode | undefined {
    return this.spec.enforcementMode;
  }

  get isBootstrapOnly(): boolean {
    return this.enforcementMode === 'bootstrap-only';
  }

  get isDryRun(): boolean {
    return this.spec.dryRun === true;
  }

  get taint(): NodeReadinessTaint | undefined {
    return this.spec.taint;
  }

  /** Taint rendered as `key=value:Effect`, matching `kubectl describe node`. */
  get taintDisplay(): string {
    const taint = this.taint;

    if (!taint?.key) {
      return '-';
    }

    const value = taint.value ? `=${taint.value}` : '';

    return `${taint.key}${value}:${taint.effect}`;
  }

  get conditionsDisplay(): string {
    if (this.conditions.length === 0) {
      return '-';
    }

    return this.conditions.map(c => `${c.type}=${c.requiredStatus}`).join(', ');
  }

  get nodeSelectorDisplay(): string {
    const selector = this.spec.nodeSelector;
    const matchLabels = Object.entries(selector?.matchLabels ?? {}).map(
      ([key, value]) => `${key}=${value}`
    );
    const matchExpressions = (selector?.matchExpressions ?? []).map(expression => {
      const values = expression.values?.length ? ` [${expression.values.join(', ')}]` : '';

      return `${expression.key} ${expression.operator}${values}`;
    });
    const parts = [...matchLabels, ...matchExpressions];

    // An empty selector matches every Node, which is worth stating explicitly
    // rather than rendering as a bare dash.
    return parts.length === 0 ? 'All nodes' : parts.join(', ');
  }

  /**
   * Status a condition is evaluated against when absent from a Node.
   *
   * Mirrors the controller's `GetDefaultStatus`: an unset `defaultStatus` means
   * `Unknown`, applied transparently at evaluation time.
   */
  effectiveDefaultStatus(requirement: ConditionRequirement): ConditionStatus {
    return requirement.defaultStatus ?? 'Unknown';
  }
}
