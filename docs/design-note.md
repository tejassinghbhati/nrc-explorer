# Where a Headlamp plugin should read node-readiness state from

Notes for [kubernetes-sigs/node-readiness-controller#327][issue], measured rather
than argued.

[issue]: https://github.com/kubernetes-sigs/node-readiness-controller/issues/327

The thread on #327 has an open architectural question: should the plugin join
rules against nodes in the browser, read the per-node `NodeReadinessEvaluation`
from [#345][pr345], or take fleet rollups from the metrics in [#344][pr344]?
Everyone answering it so far, including me, was reading code. So I built the
fleet and measured it.

[pr344]: https://github.com/kubernetes-sigs/node-readiness-controller/pull/344
[pr345]: https://github.com/kubernetes-sigs/node-readiness-controller/pull/345

## Setup

- kind, Kubernetes v1.34.0, single control plane.
- The controller built from `main`, deployed with metrics over HTTP.
- Synthetic nodes created through the API, carrying the five custom lifecycle
  conditions the rules gate on. No kubelets, so the node lifecycle controller
  eventually marks them unreachable; that does not touch the custom conditions
  or the readiness taints, which is all the plugin reads.
- 20 rules: a third selecting the whole worker fleet, the rest scoped by zone,
  alternating `bootstrap-only` and `continuous`. 40% of nodes satisfy their
  conditions, the rest are held.
- The `NodeReadinessEvaluation` CRD from #345 installed, with one object per node
  written to that exact schema. The controller half of #345 is still a draft, so
  these were written by the harness; the payload is decided by the schema and by
  how many rules apply to a node, not by who wrote the object.
- Bytes counted inside a `RoundTripper` around the client-go transport, on read
  rather than from `Content-Length`, with the client pinned to JSON because that
  is what Headlamp's proxy hands a plugin.

Reproduce with [`nrc-lab`](../lab); raw output is in [`results/`](results).

These numbers are the cost of **opening a view**: the initial list a plugin
issues before its watch takes over. That is the latency a user feels, and the
memory the browser holds for as long as the view is open. Steady-state watch
deltas are a separate and much smaller cost.

## What it costs to open each view

Response bytes, 20 rules throughout:

| Strategy | View | 50 nodes | 150 nodes | 500 nodes |
| --- | --- | ---: | ---: | ---: |
| `rule-join` (list rules + all nodes) | cluster | 608 KiB | 1.5 MiB | **5.6 MiB** |
| `metrics-rollup` (one scrape) | cluster | 156 KiB | 185 KiB | 161 KiB |
| `nre-field-selector` (`status.state=NotReady`) | cluster | 227 KiB | 469 KiB | 2.2 MiB |
| `node-join` (one node + all rules) | node | 347 KiB | 800 KiB | **2.9 MiB** |
| `nre-get` (one object) | node | 5.0 KiB | 5.0 KiB | **5.0 KiB** |

The 500-node column was measured twice, once before and once after a full
controller settle, and landed within 5% both times (5.7/3.1 MiB and 5.6/2.9 MiB).

## Finding 1: the rule objects are the expensive part, not the nodes

This is the result I did not expect, and it changes the shape of the answer.

At 500 nodes, the node drill-down built the way today's API allows costs
**2.86 MiB** to render **one node**. Almost none of that is the node. Listing
the 20 rules is 2.86 MiB on its own, about 146 KiB per rule, because each rule
carries `status.nodeEvaluations` with an entry for every node it matches. The
node being viewed is 5.6 KiB of it.

So the cluster view's 5.62 MiB decomposes as about 2.86 MiB of rule status and
2.76 MiB of nodes. The per-node status fields that #344 removes are already the
majority of what any plugin would download, and they are downloaded even when the
user is looking at a single node.

That reframes the debate in the thread. Reading `NodeReadinessRule.status` is not
a cheap fallback that a plugin can keep as a degraded path when NRE is disabled;
it is the most expensive thing on the page. Waiting for #344 to land is not just
about avoiding a field that is going away; it is the single biggest win available
to this plugin.

## Finding 2: NRE makes the node view constant

`nre-get` is **5.0 KiB at every fleet size**: 5,112 bytes at 50 nodes, 5,113 at
500. One request, one object, no client-side join, and no dependence on how big
the cluster is. Against `node-join` at 500 nodes that is a **587x** reduction.

The flatness matters more than the ratio. It means the node drill-down has no
scale limit to validate, and the "scale tests / limits" bullet on #327 becomes a
statement about the cluster view only.

The timestamps in #345 (`firstEvaluatedAt`, `taintObservedAt`, `taintAddedAt`,
`taintRemovedAt`) also answer "how long has this node been held", which the
current API cannot answer at all, because `taint.timeAdded` is only populated for
`NoExecute`.

**Recommendation:** build the node view on NRE, require the
`--enable-node-readiness-evaluation` flag, and show an explicit empty state
naming the flag when it is off. Do not carry a `node-join` fallback: at 500 nodes
it is a 3.1 MiB page built on fields the project is deleting, which is a worse
user experience than an honest empty state.

## Finding 3: "fleet rollups from metrics" has a gap that #344 does not close

The rollup gauge `node_readiness_nodes_by_state{rule,state}` is what a cluster
page would want. Two things about it are worth knowing before the design commits
to it.

**It is off by default.** It only populates when the controller runs with
`--enable-node-state-metrics`, which defaults to `false` in `cmd/main.go`. On a
default deployment the metric is absent from `/metrics` entirely, not zero but
absent. I lost an hour to this before reading the flag.

**It is computed from the field #344 removes.** `SyncNodeStateMetrics` in
`internal/controller/node_controller.go` derives the gauge by iterating
`rule.Status.NodeEvaluations`. When #344 removes those per-node entries, the
rollup loses its input. So #344 routes fleet views to a metric that #344 itself
breaks, unless the counting moves somewhere else in the same change.

That is worth resolving in #344 rather than in the plugin, and it is the one
thing here I would want a maintainer's answer on before writing UI code.

The scrape itself is cheap and, importantly, **flat**: the rollup is 20 rules x 3
states = 60 series, about 4.6 KB, at every fleet size. The full scrape is 115-190
KB, and the variation is controller runtime histograms, not fleet size. There is
no way to fetch only the rollup, because the exposition endpoint has no selector, so a
plugin either pulls the whole payload or goes through a Prometheus server and
issues PromQL, which means a datasource the plugin has to be configured with.

## Finding 4: the selectable field is useful, but not as a rollup

`status.state` is declared as a selectable field on the #345 CRD, so
`?fieldSelector=status.state=NotReady` filters server side. That is the only
API-only way to ask "which nodes are held right now" without listing the fleet.

It is not a cheap rollup though: at 500 nodes with 300 held, it returned 2.2 MiB,
because a filtered list still returns whole objects. It is the right tool for a
bounded "show me the held nodes" list with a limit, and the wrong tool for a
count.

**Recommendation for the cluster view:** counts from the metrics rollup, the
held-node list from a limited field-selector query, and per-rule detail from the
rule spec. That keeps the cluster page independent of fleet size.

## Finding 5: taint adoption is reported for taints the controller applied

`TaintAdopted` reads as "someone else put this here and I am taking it over",
which is a meaningful signal in a UI: it is exactly what you would want to
surface for a node registered with `--register-with-taints`. If it also fires for
the controller's own taints, a plugin cannot use it to mean anything.

It fires for the controller's own taints.

The first run of this experiment could not prove that, because several rules
shared a taint key and an adoption event might legitimately have been one rule
adopting another rule's taint. So the harness now gives every rule a unique key,
which makes ownership unambiguous, and the fleet was rebuilt from scratch with no
pre-existing taints on any node.

That run produced 3,412 `TaintAdded` and 364 `TaintAdopted` events. Grouping the
events by taint key and rule, pairs like this one appear with both reasons:

```
TaintAdded    readiness.k8s.io/DevicePluginReady-19:NoSchedule  nrc-lab-rule-19
TaintAdopted  readiness.k8s.io/DevicePluginReady-19:NoSchedule  nrc-lab-rule-19
```

Only `nrc-lab-rule-19` can manage that key, and the node was created untainted,
so there was nothing to adopt. The controller applied the taint and then reported
adopting it. Reproduce with `nrc-lab seed --nodes 500 --rules 20` and group the
events by reason.

This is what [#384][pr384] was about; it is currently closed unmerged.

[pr384]: https://github.com/kubernetes-sigs/node-readiness-controller/pull/384

## Finding 6: an operational note on running this at scale

At 500 nodes and 20 rules with the controller's default debug logging, the node
workqueue stalled: depth pinned at 498, one active worker, zero errors, zero
retries, and the container log frozen at 9.36 MiB, just under the 10 MiB
rotation threshold. Restarting with `--zap-log-level=error` drained the queue normally.

I am reporting the observation, not a root cause; this may well be specific to
how this kind cluster rotates container logs. But anyone trying to reproduce
scale numbers should know to turn the log level down first, and if it is not
environment-specific it is a real availability problem for a controller that
gates scheduling.

Separately, with concurrency at its default of 1, a full sweep of 500 nodes takes
several minutes at roughly 0.77 s per node reconcile. Any UI reading rule status
is therefore showing state that can be minutes stale, which is another argument
for reading node taints (updated as each node is reconciled) over rule status
(rewritten wholesale).

## What I would build

| View | Source | Why |
| --- | --- | ---: |
| Cluster counts | metrics rollup | flat in fleet size |
| Held-node list | NRE field selector, limited | server-side filter |
| Rule detail | rule spec | small, and stable across #344 |
| Node drill-down | NRE get | 5 KiB, constant |
| Node lifecycle history | Node events | already emitted, no controller change |

Nothing here needs the per-node fields of `NodeReadinessRule.status`, so the
plugin and #344 do not block each other.

The plugin in this repo implements the current-API version of all of it, because
that is what runs against a cluster today: rule list with live counts, rule
detail, and readiness panels on Headlamp's own Node page. Every per-node
derivation reads node taints and annotations rather than rule status, so moving
to NRE is a datasource swap behind one interface rather than a rewrite.
