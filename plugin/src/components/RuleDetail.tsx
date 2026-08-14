import { K8s } from '@kinvolk/headlamp-plugin/lib';
import {
  Link,
  NameValueTable,
  SectionBox,
  SimpleTable,
} from '@kinvolk/headlamp-plugin/lib/components/common';
import { useParams } from 'react-router-dom';
import { NodeReadinessRule } from '../resources/nodeReadinessRule';
import {
  NodeLike,
  NodeRuleEvaluation,
  evaluateRule,
  summarizeRule,
} from '../resources/nodeReadinessState';
import StateChip from './StateChip';

/** Row shown in the per-rule Node table. */
interface NodeRow {
  evaluation: NodeRuleEvaluation;
}

/**
 * Rule detail: what this rule is, and which Nodes it currently holds.
 *
 * The Node table is the answer to "who is this rule blocking right now", which
 * is the question the rule list makes a reader ask.
 */
export default function RuleDetail() {
  const { name } = useParams<{ name: string }>();
  const [rule] = NodeReadinessRule.useGet(name);
  const [nodes] = K8s.ResourceClasses.Node.useList();

  if (!rule) {
    return null;
  }

  const nodeList = (nodes ?? []) as unknown as NodeLike[];
  const evaluations = nodes === null ? [] : evaluateRule(nodeList, rule.jsonData);
  const summary = nodes === null ? null : summarizeRule(nodeList, rule.jsonData);
  const rows: NodeRow[] = evaluations.map(evaluation => ({ evaluation }));

  return (
    <>
      <SectionBox title={rule.metadata.name} backLink>
        <NameValueTable
          rows={[
            { name: 'Enforcement mode', value: rule.enforcementMode ?? '-' },
            { name: 'Taint', value: rule.taintDisplay },
            { name: 'Required conditions', value: rule.conditionsDisplay },
            { name: 'Node selector', value: rule.nodeSelectorDisplay },
            { name: 'Dry run', value: rule.spec.dryRun ? 'Yes' : 'No' },
            {
              name: 'Impact',
              value: summary
                ? `${summary.matched} matched, ${summary.gated} gated, ${summary.satisfied} satisfied, ${summary.bootstrapCompleted} bootstrap done`
                : 'Loading nodes…',
            },
          ]}
        />
      </SectionBox>

      <SectionBox title="Nodes matched by this rule">
        <SimpleTable
          columns={[
            {
              label: 'Node',
              getter: (row: NodeRow) => (
                <Link routeName="node" params={{ name: row.evaluation.nodeName }}>
                  {row.evaluation.nodeName}
                </Link>
              ),
            },
            {
              label: 'State',
              getter: (row: NodeRow) => <StateChip state={row.evaluation.state} />,
            },
            {
              label: 'Blocking conditions',
              getter: (row: NodeRow) =>
                row.evaluation.unsatisfiedConditions
                  .map(condition => `${condition.type} is ${condition.currentStatus}`)
                  .join(', ') || '-',
            },
            {
              label: 'Reason',
              getter: (row: NodeRow) =>
                row.evaluation.unsatisfiedConditions.find(condition => condition.reason)?.reason ??
                '-',
            },
          ]}
          data={rows}
          emptyMessage={nodes === null ? 'Loading nodes…' : 'No nodes match this rule.'}
        />
      </SectionBox>
    </>
  );
}
