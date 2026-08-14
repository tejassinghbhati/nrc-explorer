import {
  registerDetailsViewSection,
  registerRoute,
  registerSidebarEntry,
} from '@kinvolk/headlamp-plugin/lib';
import NodeReadinessPanel from './components/NodeReadinessPanel';
import RuleDetail from './components/RuleDetail';
import RuleList from './components/RuleList';
import { nodeReadinessRouteNames, nodeReadinessRoutePaths } from './utils/nodeReadinessRoutes';

registerSidebarEntry({
  parent: null,
  name: 'node-readiness',
  label: 'Node Readiness',
  icon: 'mdi:gate',
  url: nodeReadinessRoutePaths.rulesList,
});

registerSidebarEntry({
  parent: 'node-readiness',
  name: nodeReadinessRouteNames.rulesList,
  label: 'Rules',
  url: nodeReadinessRoutePaths.rulesList,
});

registerRoute({
  path: nodeReadinessRoutePaths.rulesList,
  sidebar: nodeReadinessRouteNames.rulesList,
  name: nodeReadinessRouteNames.rulesList,
  exact: true,
  component: () => <RuleList />,
});

registerRoute({
  path: nodeReadinessRoutePaths.ruleDetail,
  sidebar: nodeReadinessRouteNames.rulesList,
  name: nodeReadinessRouteNames.ruleDetail,
  exact: true,
  component: () => <RuleDetail />,
});

/**
 * Add the readiness panels to Headlamp's own Node detail page.
 *
 * A user asking why a node is not accepting workloads is already looking at
 * that page, so the answer belongs there rather than behind another navigation
 * step in a plugin-only view.
 */
registerDetailsViewSection(({ resource }) => {
  if (resource?.kind !== 'Node') {
    return null;
  }

  return <NodeReadinessPanel resource={resource} />;
});
