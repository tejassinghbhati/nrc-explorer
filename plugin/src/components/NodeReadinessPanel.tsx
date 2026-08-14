import { Link, SectionBox, SimpleTable } from '@kinvolk/headlamp-plugin/lib/components/common';
import Event from '@kinvolk/headlamp-plugin/lib/K8s/event';
import { NodeReadinessRule, NodeReadinessTaint } from '../resources/nodeReadinessRule';
import {
  ConditionEvaluation,
  NodeLike,
  NodeRuleEvaluation,
  RuleLike,
  evaluateNode,
  nodeReadinessTaints,
} from '../resources/nodeReadinessState';
import { nodeReadinessEventReasons } from '../utils/nodeReadinessApi';
import { nodeReadinessRouteNames } from '../utils/nodeReadinessRoutes';
import StateChip from './StateChip';

/**
 * The rule that manages a taint, matched on key and effect.
 *
 * A readiness taint with no owning rule is worth showing as such: it means the
 * rule was deleted, or the taint was applied by something else entirely, and
 * either way nothing is going to remove it.
 */
function owningRule(taint: NodeReadinessTaint, rules: RuleLike[]): string | undefined {
  return rules.find(
    rule => rule.spec?.taint?.key === taint.key && rule.spec?.taint?.effect === taint.effect
  )?.metadata.name;
}

/** Row in the per-rule table on a Node. */
interface RuleRow {
  rule: RuleLike;
  evaluation: NodeRuleEvaluation;
}

/** Row in the flattened condition table. */
interface ConditionRow {
  ruleName: string;
  condition: ConditionEvaluation;
}

/** Minimal shape of the Event objects this panel renders. */
interface EventLike {
  metadata: { name: string; uid?: string; creationTimestamp?: string };
  reason?: string;
  message?: string;
  lastTimestamp?: string;
  eventTime?: string;
}

/**
 * Best available timestamp for an Event.
 *
 * The controller emits events through the new `events.k8s.io` path, where
 * `lastTimestamp` is often unset and `eventTime` carries the value instead;
 * creation time is the last resort so the column never renders as a bare dash.
 */
function eventTime(event: EventLike): string {
  const timestamp = event.lastTimestamp ?? event.eventTime ?? event.metadata.creationTimestamp;

  return timestamp ? new Date(timestamp).toLocaleString() : '-';
}

export interface NodeReadinessPanelProps {
  /** The Node whose detail page this panel is rendered into. */
  resource: { jsonData: NodeLike; metadata: { name: string } } | null;
}

/**
 * Panel added to Headlamp's built-in Node detail page.
 *
 * This is where the question the controller exists to answer belongs: a user
 * looking at a Node that is not accepting workloads is already on this page,
 * and today has to leave it for kubectl to find out which rule is holding the
 * Node and why.
 */
export default function NodeReadinessPanel({ resource }: NodeReadinessPanelProps) {
  const [rules] = NodeReadinessRule.useList();

  // Only the events this Node's readiness lifecycle produced are interesting
  // here, and a field selector keeps that filtering on the API server rather
  // than pulling every event in the cluster into the browser.
  const [events] = Event.useList({
    fieldSelector: resource
      ? `involvedObject.name=${resource.metadata.name},involvedObject.kind=Node`
      : undefined,
  });

  if (!resource) {
    return null;
  }

  const node = resource.jsonData;
  const ruleList = (rules ?? []).map(rule => rule.jsonData as RuleLike);
  const applicable = rules === null ? [] : evaluateNode(node, ruleList);

  const ruleRows: RuleRow[] = applicable.map(({ rule, evaluation }) => ({ rule, evaluation }));

  const conditionRows: ConditionRow[] = applicable.flatMap(({ rule, evaluation }) =>
    evaluation.conditions.map(condition => ({ ruleName: rule.metadata.name, condition }))
  );

  const taints = nodeReadinessTaints(node);

  const readinessEvents = ((events ?? []) as unknown as EventLike[]).filter(event =>
    nodeReadinessEventReasons.includes(event.reason as (typeof nodeReadinessEventReasons)[number])
  );

  const gating = ruleRows.filter(row => row.evaluation.state === 'gated');

  return (
    <>
      <SectionBox
        title="Node readiness"
        subtitle={
          rules === null
            ? 'Loading rules…'
            : gating.length === 0
              ? 'No readiness rule is currently blocking this node.'
              : `${gating.length} rule${gating.length === 1 ? '' : 's'} currently blocking scheduling on this node.`
        }
      >
        <SimpleTable
          columns={[
            {
              label: 'Rule',
              getter: (row: RuleRow) => (
                <Link
                  routeName={nodeReadinessRouteNames.ruleDetail}
                  params={{ name: row.rule.metadata.name }}
                >
                  {row.rule.metadata.name}
                </Link>
              ),
            },
            {
              label: 'State',
              getter: (row: RuleRow) => <StateChip state={row.evaluation.state} />,
            },
            {
              label: 'Mode',
              getter: (row: RuleRow) => row.rule.spec?.enforcementMode ?? '-',
            },
            {
              label: 'Taint',
              getter: (row: RuleRow) =>
                row.evaluation.taint
                  ? `${row.evaluation.taint.key}:${row.evaluation.taint.effect}`
                  : '-',
            },
            {
              label: 'Blocking',
              getter: (row: RuleRow) =>
                row.evaluation.unsatisfiedConditions.map(condition => condition.type).join(', ') ||
                '-',
            },
          ]}
          data={ruleRows}
          emptyMessage={
            rules === null ? 'Loading rules…' : 'No NodeReadinessRule selects this node.'
          }
        />
      </SectionBox>

      <SectionBox
        title="Readiness conditions"
        subtitle="Conditions the rules above require, and what this node reports for each."
      >
        <SimpleTable
          columns={[
            { label: 'Condition', getter: (row: ConditionRow) => row.condition.type },
            { label: 'Required by', getter: (row: ConditionRow) => row.ruleName },
            { label: 'Required', getter: (row: ConditionRow) => row.condition.requiredStatus },
            {
              label: 'Reported',
              getter: (row: ConditionRow) =>
                // A condition the node never reports is the most confusing case
                // to debug from kubectl, so it is called out rather than shown
                // as a bare Unknown that looks like the node said something.
                row.condition.missing
                  ? `${row.condition.currentStatus} (not reported)`
                  : row.condition.currentStatus,
            },
            { label: 'Reason', getter: (row: ConditionRow) => row.condition.reason ?? '-' },
            { label: 'Message', getter: (row: ConditionRow) => row.condition.message ?? '-' },
          ]}
          data={conditionRows}
          emptyMessage="No readiness conditions apply to this node."
        />
      </SectionBox>

      <SectionBox
        title="Controller-managed taints"
        subtitle="Taints on this node carrying the readiness.k8s.io/ prefix."
      >
        <SimpleTable
          columns={[
            { label: 'Key', getter: (taint: NodeReadinessTaint) => taint.key },
            { label: 'Value', getter: (taint: NodeReadinessTaint) => taint.value ?? '-' },
            { label: 'Effect', getter: (taint: NodeReadinessTaint) => taint.effect },
            {
              // Naming the owning rule is more useful than `timeAdded`, which
              // the API server only populates for NoExecute taints and which is
              // therefore empty for every taint this controller applies.
              label: 'Managed by',
              getter: (taint: NodeReadinessTaint) => owningRule(taint, ruleList) ?? 'Unclaimed',
            },
          ]}
          data={taints}
          emptyMessage="No readiness taints on this node."
        />
      </SectionBox>

      <SectionBox
        title="Readiness lifecycle events"
        subtitle="Taint and bootstrap transitions the controller recorded for this node."
      >
        <SimpleTable
          columns={[
            { label: 'Reason', getter: (event: EventLike) => event.reason ?? '-' },
            { label: 'Message', getter: (event: EventLike) => event.message ?? '-' },
            { label: 'Time', getter: eventTime },
          ]}
          data={readinessEvents}
          emptyMessage={
            events === null ? 'Loading events…' : 'No readiness events recorded for this node.'
          }
        />
      </SectionBox>
    </>
  );
}
