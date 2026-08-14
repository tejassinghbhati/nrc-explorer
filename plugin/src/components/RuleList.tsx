import { K8s } from '@kinvolk/headlamp-plugin/lib';
import { ResourceListView } from '@kinvolk/headlamp-plugin/lib/CommonComponents';
import { useMemo } from 'react';
import { NodeReadinessRule } from '../resources/nodeReadinessRule';
import { NodeLike, RuleSummary, summarizeRule } from '../resources/nodeReadinessState';

/**
 * Cluster view: every NodeReadinessRule and how many Nodes it is holding.
 *
 * The counts are derived here from Node taints rather than read from
 * `NodeReadinessRule.status`, because the per-node fields of that status are
 * being removed for scalability.
 *
 * @see https://github.com/kubernetes-sigs/node-readiness-controller/issues/111
 */
export default function RuleList() {
  const [nodes] = K8s.ResourceClasses.Node.useList();
  const [rules] = NodeReadinessRule.useList();

  const loaded = nodes !== null && rules !== null;

  // Every count column reads the same derivation, and the derivation walks the
  // whole node list once per rule. Computing it per cell would repeat that work
  // for every column of every row on every render, which at 500 nodes and 20
  // rules is tens of thousands of evaluations for one repaint.
  const summaries = useMemo(() => {
    const byRule = new Map<string, RuleSummary>();

    if (!loaded) {
      return byRule;
    }

    const nodeList = nodes as unknown as NodeLike[];

    for (const rule of rules) {
      byRule.set(rule.metadata.name, summarizeRule(nodeList, rule.jsonData));
    }

    return byRule;
  }, [nodes, rules, loaded]);

  // Nodes are still loading on the first render, and reporting "0 gated" then
  // would read as a healthy fleet rather than as missing data.
  function countCell(rule: NodeReadinessRule, pick: (summary: RuleSummary) => number): string {
    const summary = summaries.get(rule.metadata.name);

    if (summary === undefined) {
      return '…';
    }

    return String(pick(summary));
  }

  return (
    <ResourceListView
      title="Node readiness rules"
      resourceClass={NodeReadinessRule}
      columns={[
        'name',
        {
          id: 'mode',
          label: 'Mode',
          getValue: (rule: NodeReadinessRule) => rule.enforcementMode ?? '-',
        },
        {
          id: 'taint',
          label: 'Taint',
          getValue: (rule: NodeReadinessRule) => rule.taintDisplay,
        },
        {
          id: 'selector',
          label: 'Selector',
          getValue: (rule: NodeReadinessRule) => rule.nodeSelectorDisplay,
        },
        {
          id: 'matched',
          label: 'Matched',
          getValue: (rule: NodeReadinessRule) => countCell(rule, summary => summary.matched),
        },
        {
          id: 'gated',
          label: 'Gated',
          getValue: (rule: NodeReadinessRule) => countCell(rule, summary => summary.gated),
        },
        {
          id: 'satisfied',
          label: 'Satisfied',
          getValue: (rule: NodeReadinessRule) => countCell(rule, summary => summary.satisfied),
        },
        {
          id: 'bootstrapCompleted',
          label: 'Bootstrap done',
          getValue: (rule: NodeReadinessRule) =>
            countCell(rule, summary => summary.bootstrapCompleted),
        },
        'age',
      ]}
    />
  );
}
