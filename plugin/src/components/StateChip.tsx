import { StatusLabel } from '@kinvolk/headlamp-plugin/lib/components/common';
import { NodeRuleState } from '../resources/nodeReadinessState';

/** Human label for each state a Node can be in for a rule. */
const stateLabels: Record<NodeRuleState, string> = {
  gated: 'Gated',
  'bootstrap-completed': 'Bootstrap done',
  satisfied: 'Satisfied',
};

/**
 * Headlamp status colour for each state.
 *
 * `gated` is the only state that blocks scheduling, so it is the only one shown
 * as an error. A bootstrap-only rule that has released a node is reported as a
 * neutral fact rather than as success, because the rule has stopped watching
 * the node and its conditions may since have regressed.
 */
const stateStatuses: Record<NodeRuleState, 'success' | 'error' | ''> = {
  gated: 'error',
  'bootstrap-completed': '',
  satisfied: 'success',
};

export interface StateChipProps {
  state: NodeRuleState;
}

/** Chip rendering a Node's state for one rule. */
export default function StateChip({ state }: StateChipProps) {
  return <StatusLabel status={stateStatuses[state]}>{stateLabels[state]}</StatusLabel>;
}
