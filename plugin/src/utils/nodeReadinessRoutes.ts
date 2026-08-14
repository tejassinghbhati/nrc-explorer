export const nodeReadinessRouteNames = {
  rulesList: 'node-readiness-rules-list',
  ruleDetail: 'node-readiness-rule-detail',
} as const;

export const nodeReadinessRoutePaths = {
  rulesList: '/node-readiness/rules',
  ruleDetail: '/node-readiness/rules/:name',
} as const;
