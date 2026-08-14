import {
  NodeLike,
  RuleLike,
  evaluateConditions,
  evaluateNodeAgainstRule,
  hasBootstrapCompleted,
  nodeMatchesSelector,
  nodeReadinessTaints,
  summarizeRule,
} from './nodeReadinessState';

/** Rule gating on one custom condition, scoped to a zone. */
function zoneRule(overrides: Partial<RuleLike['spec']> = {}): RuleLike {
  return {
    metadata: { name: 'cni-ready', uid: 'rule-uid-1' },
    spec: {
      conditions: [{ type: 'network.kubernetes.io/CNIReady', requiredStatus: 'True' }],
      enforcementMode: 'continuous',
      taint: { key: 'readiness.k8s.io/CNIReady', value: 'pending', effect: 'NoSchedule' },
      nodeSelector: { matchLabels: { 'topology.kubernetes.io/zone': 'us-central1-a' } },
      ...overrides,
    },
  };
}

/** Node in the rule's zone, reporting the gated condition as False. */
function gatedNode(): NodeLike {
  return {
    metadata: {
      name: 'node-a',
      labels: { 'topology.kubernetes.io/zone': 'us-central1-a' },
    },
    spec: {
      taints: [
        { key: 'readiness.k8s.io/CNIReady', value: 'pending', effect: 'NoSchedule' },
        { key: 'node.kubernetes.io/unreachable', effect: 'NoSchedule' },
      ],
    },
    status: {
      conditions: [
        {
          type: 'network.kubernetes.io/CNIReady',
          status: 'False',
          reason: 'CNINotReady',
          message: 'waiting for the CNI plugin',
        },
      ],
    },
  };
}

describe('nodeMatchesSelector', () => {
  it('matches every node when the selector is absent', () => {
    expect(nodeMatchesSelector(gatedNode(), undefined)).toBe(true);
  });

  it('matches every node when the selector is empty', () => {
    expect(nodeMatchesSelector(gatedNode(), {})).toBe(true);
  });

  it('rejects a node whose label value differs', () => {
    const node = gatedNode();
    node.metadata.labels = { 'topology.kubernetes.io/zone': 'us-central1-b' };

    expect(nodeMatchesSelector(node, zoneRule().spec!.nodeSelector)).toBe(false);
  });

  it('honours Exists and DoesNotExist', () => {
    const node = gatedNode();

    expect(
      nodeMatchesSelector(node, {
        matchExpressions: [{ key: 'topology.kubernetes.io/zone', operator: 'Exists' }],
      })
    ).toBe(true);

    expect(
      nodeMatchesSelector(node, {
        matchExpressions: [{ key: 'topology.kubernetes.io/zone', operator: 'DoesNotExist' }],
      })
    ).toBe(false);
  });

  it('treats an unrecognised operator as a non-match rather than widening it', () => {
    expect(
      nodeMatchesSelector(gatedNode(), {
        matchExpressions: [{ key: 'zone', operator: 'GreaterThan', values: ['1'] }],
      })
    ).toBe(false);
  });
});

describe('evaluateConditions', () => {
  it('reports a satisfied condition with the reported reason', () => {
    const node = gatedNode();
    node.status!.conditions![0].status = 'True';

    const [result] = evaluateConditions(node, zoneRule());

    expect(result.satisfied).toBe(true);
    expect(result.missing).toBe(false);
    expect(result.currentStatus).toBe('True');
  });

  it('falls back to Unknown when the node never reports the condition', () => {
    const node = gatedNode();
    node.status!.conditions = [];

    const [result] = evaluateConditions(node, zoneRule());

    expect(result.missing).toBe(true);
    expect(result.currentStatus).toBe('Unknown');
    expect(result.satisfied).toBe(false);
  });

  it('uses the configured defaultStatus for an absent condition', () => {
    const node = gatedNode();
    node.status!.conditions = [];

    const rule = zoneRule({
      conditions: [
        {
          type: 'network.kubernetes.io/CNIReady',
          requiredStatus: 'True',
          defaultStatus: 'True',
        },
      ],
    });

    const [result] = evaluateConditions(node, rule);

    expect(result.currentStatus).toBe('True');
    expect(result.satisfied).toBe(true);
  });
});

describe('nodeReadinessTaints', () => {
  it('returns only taints the controller manages', () => {
    const taints = nodeReadinessTaints(gatedNode());

    expect(taints).toHaveLength(1);
    expect(taints[0].key).toBe('readiness.k8s.io/CNIReady');
  });
});

describe('hasBootstrapCompleted', () => {
  it('recognises the UID-suffixed annotation', () => {
    const node = gatedNode();
    node.metadata.annotations = { 'readiness.k8s.io/bootstrap-completed-rule-uid-1': '{}' };

    expect(hasBootstrapCompleted(node, zoneRule())).toBe(true);
  });

  it('recognises the older name-suffixed annotation', () => {
    const node = gatedNode();
    node.metadata.annotations = { 'readiness.k8s.io/bootstrap-completed-cni-ready': '{}' };

    expect(hasBootstrapCompleted(node, zoneRule())).toBe(true);
  });
});

describe('evaluateNodeAgainstRule', () => {
  it('reports a node carrying the rule taint as gated', () => {
    const evaluation = evaluateNodeAgainstRule(gatedNode(), zoneRule());

    expect(evaluation.state).toBe('gated');
    expect(evaluation.unsatisfiedConditions).toHaveLength(1);
    expect(evaluation.unsatisfiedConditions[0].reason).toBe('CNINotReady');
  });

  it('reports a released node as satisfied', () => {
    const node = gatedNode();
    node.spec!.taints = [];
    node.status!.conditions![0].status = 'True';

    expect(evaluateNodeAgainstRule(node, zoneRule()).state).toBe('satisfied');
  });

  it('prefers the taint over the bootstrap annotation', () => {
    // A bootstrap-only rule can have released a node once and re-gated it
    // later, and the taint is what actually blocks scheduling.
    const node = gatedNode();
    node.metadata.annotations = { 'readiness.k8s.io/bootstrap-completed-rule-uid-1': '{}' };

    expect(evaluateNodeAgainstRule(node, zoneRule()).state).toBe('gated');
  });

  it('reports bootstrap-completed once the taint is gone', () => {
    const node = gatedNode();
    node.spec!.taints = [];
    node.metadata.annotations = { 'readiness.k8s.io/bootstrap-completed-rule-uid-1': '{}' };

    expect(evaluateNodeAgainstRule(node, zoneRule()).state).toBe('bootstrap-completed');
  });
});

describe('summarizeRule', () => {
  it('counts only the nodes the selector matches', () => {
    const inZone = gatedNode();

    const released = gatedNode();
    released.metadata.name = 'node-b';
    released.spec!.taints = [];
    released.status!.conditions![0].status = 'True';

    const otherZone = gatedNode();
    otherZone.metadata.name = 'node-c';
    otherZone.metadata.labels = { 'topology.kubernetes.io/zone': 'us-central1-b' };

    const summary = summarizeRule([inZone, released, otherZone], zoneRule());

    expect(summary).toEqual({
      matched: 2,
      gated: 1,
      bootstrapCompleted: 0,
      satisfied: 1,
    });
  });
});
