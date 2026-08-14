# nrc-explorer

A Headlamp plugin that answers "why is this node not accepting workloads?" for
clusters running [node-readiness-controller][nrc], and a Go harness that measures
what each way of building that plugin costs at fleet scale.

[nrc]: https://github.com/kubernetes-sigs/node-readiness-controller

The plugin is the deliverable. The harness exists because building the plugin
runs straight into an open design question on [node-readiness-controller#327][issue],
and that question is easier to answer with numbers than with opinions:

> Should the plugin join rules against nodes in the browser, read the per-node
> `NodeReadinessEvaluation` proposed in [#345][pr345], or take fleet rollups from
> the metrics described in [#344][pr344]?

[issue]: https://github.com/kubernetes-sigs/node-readiness-controller/issues/327
[pr344]: https://github.com/kubernetes-sigs/node-readiness-controller/pull/344
[pr345]: https://github.com/kubernetes-sigs/node-readiness-controller/pull/345

Everything here was measured on a live kind cluster running the controller from
`main`, not estimated from reading the code.

## At a glance

```mermaid
flowchart LR
    subgraph browser["Headlamp, this plugin"]
        direction TB
        RL["Rules list"]
        RD["Rule detail"]
        NP["Node page panels"]
    end

    subgraph api["Kubernetes API"]
        direction TB
        R["NodeReadinessRule<br/>spec"]
        N["Node<br/>taints, conditions, annotations"]
        E["Event<br/>TaintAdded, TaintRemoved,<br/>TaintAdopted, BootstrapCompleted"]
    end

    NRC["node-readiness-controller"]
    MET["controller metrics endpoint"]
    LAB["nrc-lab"]

    browser -->|watch, read only| api
    NRC -->|applies taints, emits events| api
    NRC --> MET
    LAB -->|seeds fleets, measures cost| api
    LAB -->|scrapes| MET

    style browser fill:#e8f0fe,stroke:#4285f4
    style api fill:#e6f4ea,stroke:#34a853
    style NRC fill:#fef7e0,stroke:#fbbc04
    style MET fill:#fef7e0,stroke:#fbbc04
```

The plugin reads **node taints and annotations**, never
`NodeReadinessRule.status.appliedNodes` or `.nodeEvaluations`. Those fields are
being removed for scalability ([#111][i111]), so a plugin built on them would be
built on something the project is deleting. That decision turned out to matter
more than expected: see [Results](#results).

[i111]: https://github.com/kubernetes-sigs/node-readiness-controller/issues/111

## The plugin

Three read-only views.

### Cluster view

Every `NodeReadinessRule` with live counts of the nodes it matches, gates and has
released.

![Rules list](docs/screenshots/rules-list.png)

### Node page panels

Added to Headlamp's own Node detail page, because a user asking why a node is not
accepting workloads is already on that page and today has to leave it for
`kubectl`.

![Node readiness panel](docs/screenshots/node-gated.png)

Four panels: the rules that apply and their state, per-condition pass/fail with
the reason the node reported, the controller-managed taints with their owning
rule, and the taint lifecycle events.

![Readiness conditions](docs/screenshots/node-gated-conditions.png)

![Lifecycle events](docs/screenshots/node-gated-events.png)

### How a node's state is decided

The taint is what actually blocks scheduling, so its presence outranks both the
bootstrap annotation and the condition results when reporting state.

```mermaid
flowchart TD
    START(["Node and rule"]) --> SEL{"Node labels match<br/>spec.nodeSelector?"}
    SEL -->|no| SKIP["Rule does not apply"]
    SEL -->|yes| COND["Evaluate every required condition.<br/>Absent conditions use defaultStatus,<br/>which itself defaults to Unknown"]

    COND --> TAINT{"Rule's taint present<br/>on the node?"}
    TAINT -->|yes| GATED["GATED<br/>scheduling blocked"]
    TAINT -->|no| ANN{"Bootstrap-completed<br/>annotation present?"}

    ANN -->|yes| BOOT["BOOTSTRAP COMPLETED<br/>released, no longer re-evaluated"]
    ANN -->|no| SAT["SATISFIED<br/>rule applies and is not gating"]

    style GATED fill:#fce8e6,stroke:#d93025
    style BOOT fill:#f1f3f4,stroke:#5f6368
    style SAT fill:#e6f4ea,stroke:#34a853
    style SKIP fill:#f1f3f4,stroke:#5f6368
```

The same derivation runs twice in this repo: once in TypeScript for the plugin
([`nodeReadinessState.ts`](plugin/src/resources/nodeReadinessState.ts)) and once
in Go for the harness ([`eval.go`](lab/internal/eval/eval.go)), so the benchmark
does the work a browser would do rather than only measuring the listing.

### Node lifecycle under a rule

```mermaid
stateDiagram-v2
    [*] --> Registered: node joins
    Registered --> Gated: rule matches and<br/>conditions are not met
    Gated --> Released: every condition satisfied
    Released --> Gated: continuous mode,<br/>a condition regresses
    Released --> BootstrapCompleted: bootstrap-only mode
    BootstrapCompleted --> [*]: never re-evaluated

    note right of Gated
        TaintAdded emitted
    end note

    note right of BootstrapCompleted
        annotation written,
        BootstrapCompleted emitted
    end note
```

## Demonstration

From an empty cluster to the screenshots above, in five steps.

```mermaid
flowchart LR
    A["1. kind cluster<br/>and controller"] --> B["2. nrc-lab seed<br/>500 nodes, 20 rules"]
    B --> C["3. controller gates<br/>301 of 501 nodes"]
    C --> D["4. Headlamp<br/>with the plugin"]
    D --> E["5. nrc-lab bench<br/>measured costs"]
    C --> F["nrc-lab flip<br/>watch it update live"]

    style A fill:#e8f0fe,stroke:#4285f4
    style E fill:#e6f4ea,stroke:#34a853
    style F fill:#fef7e0,stroke:#fbbc04
```

**1. Cluster and controller.**

```bash
kind create cluster --name nrc-lab --image kindest/node:v1.34.0

git clone https://github.com/kubernetes-sigs/node-readiness-controller
cd node-readiness-controller
make docker-build kind-load KIND_CLUSTER=nrc-lab
kubectl apply -f config/crd/bases
make deploy-with-metrics

# The fleet rollup gauge is off by default. Without this flag the
# cluster-level metric is absent from the metrics endpoint entirely.
kubectl -n nrr-system patch deploy nrr-controller-manager --type=json \
  -p '[{"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"--enable-node-state-metrics"}]'
```

**2. Seed a fleet.** 500 synthetic nodes carrying the custom lifecycle
conditions the rules gate on, and 20 rules, a third fleet-wide and the rest
scoped by zone.

```console
$ nrc-lab seed --nodes 500 --rules 20
created 20 rules
created 500 nodes in 35.611s
```

**3. Watch the controller gate them.** 40% of the nodes satisfy their conditions,
so 300 stay held.

```console
$ kubectl get nodereadinessrules
NAME              MODE             TAINT                          EFFECT       AGE
nrc-lab-rule-00   bootstrap-only   readiness.k8s.io/CNIReady-00   NoSchedule   3m
nrc-lab-rule-01   continuous       readiness.k8s.io/CSIReady-01   NoSchedule   3m
...

$ kubectl get node nrc-lab-node-0400 -o jsonpath='{.spec.taints[*].key}'
readiness.k8s.io/DevicePluginReady-19 readiness.k8s.io/AgentReady-07 ...
```

**4. Point Headlamp at it.** See [Running the plugin](#running-the-plugin). The
node above renders as the screenshots in this README.

**5. Measure.**

```console
$ nrc-lab bench
fleet: 501 nodes, 20 rules, drill-down target nrc-lab-node-0000

VIEW     STRATEGY            SOURCE                              REQUESTS  OBJECTS  BYTES      TIME
cluster  rule-join           current API                         2         521      5.6 MiB    301ms
cluster  metrics-rollup      #344 observability design           1         393      161.0 KiB  17ms
node     node-join           current API                         2         21       2.9 MiB    167ms
node     nre-get             #345 NodeReadinessEvaluation        1         1        5.0 KiB    3ms
cluster  nre-field-selector  #345 selectable field status.state  1         301      2.2 MiB    131ms
```

**Live updates.** `flip` moves node conditions between satisfied and failing
while a view is open, so the counts move without a reload.

```console
$ nrc-lab flip --ready --count 50
set conditions to satisfied on 50 nodes
```

## The harness

`nrc-lab` creates synthetic nodes through the API, so the controller does real
work against a fleet far larger than a laptop can run kubelets for.

```mermaid
flowchart TD
    Q["How should the plugin<br/>read readiness state?"]

    Q --> CV["Cluster view"]
    Q --> NV["Node drill-down"]

    CV --> S1["rule-join<br/>list rules and all nodes<br/>5.6 MiB"]
    CV --> S2["metrics-rollup<br/>one scrape<br/>161 KiB"]
    CV --> S3["nre-field-selector<br/>server-side filter<br/>2.2 MiB"]

    NV --> S4["node-join<br/>one node and all rules<br/>2.9 MiB"]
    NV --> S5["nre-get<br/>one object<br/>5.0 KiB"]

    style S2 fill:#e6f4ea,stroke:#34a853
    style S5 fill:#e6f4ea,stroke:#34a853
    style S1 fill:#fce8e6,stroke:#d93025
    style S4 fill:#fce8e6,stroke:#d93025
```

Response bytes are counted inside an `http.RoundTripper` wrapped around the
client-go transport, on read rather than from `Content-Length`, so chunked and
compressed responses are measured honestly. The client is pinned to JSON because
that is what Headlamp's proxy hands a plugin; measuring protobuf would understate
every number here.

```bash
cd lab
go build -o nrc-lab ./cmd/nrc-lab

./nrc-lab seed --nodes 500 --rules 20 --evaluations
./nrc-lab bench --out ../docs/results/bench-500-nodes.json
./nrc-lab flip --ready --count 50
./nrc-lab clean
```

Everything it creates carries `nrc-explorer.dev/managed=true`, and `clean`
deletes exactly that. It will not touch a node it did not create.

## Results

Response bytes to open one view, 20 rules throughout:

| Strategy | View | 50 nodes | 150 nodes | 500 nodes |
| --- | --- | ---: | ---: | ---: |
| `rule-join` | cluster | 608 KiB | 1.5 MiB | 5.6 MiB |
| `metrics-rollup` | cluster | 156 KiB | 185 KiB | 161 KiB |
| `nre-field-selector` | cluster | 227 KiB | 469 KiB | 2.2 MiB |
| `node-join` | node | 347 KiB | 800 KiB | 2.9 MiB |
| `nre-get` | node | 5.0 KiB | 5.0 KiB | 5.0 KiB |

The 500-node column was measured twice, before and after a full controller
settle, and landed within 5% both times.

### Finding 1: the rule objects are the expensive part, not the nodes

At 500 nodes, rendering **one node's** drill-down costs 2.86 MiB. Almost none of
it is the node.

```mermaid
pie showData title Node drill-down payload at 500 nodes, in KiB
    "NodeReadinessRule status, 20 rules" : 2924
    "The node being viewed" : 6
```

Each rule carries `status.nodeEvaluations` with an entry for every node it
matches, about 146 KiB per rule at this size, so listing the rules costs 2.86 MiB
and the node itself costs 5.6 KiB. The cluster view splits more evenly, 2.86 MiB
of rule status against 2.76 MiB of nodes, but the fields #344 removes are the
larger half of it either way, and they are downloaded even when the user is
looking at a single node.

That reframes the argument on #327: rule status is not a cheap fallback to keep
for when NRE is disabled, it is the most expensive thing on the page.

### Finding 2: the fleet rollup metric is off by default and depends on the field #344 deletes

`node_readiness_nodes_by_state` only populates with `--enable-node-state-metrics`,
which defaults to `false`. On a default deployment the metric is absent from the
metrics endpoint entirely, not zero but absent.

It is also computed by iterating `rule.Status.NodeEvaluations`, so when #344
removes those entries the rollup loses its input. #344 routes fleet views to a
metric that #344 itself breaks. This is the one thing worth a maintainer's answer
before writing UI code.

### Finding 3: a per-node evaluation object is flat

`nre-get` is 5,112 bytes at 50 nodes and 5,113 at 500. One request, one object,
no client-side join, and no dependence on cluster size. Against `node-join` at
500 nodes that is a 587x reduction, and the flatness matters more than the ratio:
the node view has no scale limit to validate at all.

### Finding 4: the controller reports adopting taints it applied itself

`TaintAdopted` reads as "someone else put this here and I am taking it over",
which is a useful signal for nodes registered with `--register-with-taints`. If
it also fires for the controller's own taints, a plugin cannot use it to mean
anything.

With a unique taint key per rule and a fleet built from untainted nodes, the same
rule emits both reasons for its own key:

```
TaintAdded    readiness.k8s.io/DevicePluginReady-19:NoSchedule  nrc-lab-rule-19
TaintAdopted  readiness.k8s.io/DevicePluginReady-19:NoSchedule  nrc-lab-rule-19
```

Only `nrc-lab-rule-19` can manage that key and the node was created untainted, so
there was nothing to adopt. The run produced 3,412 `TaintAdded` against 364
`TaintAdopted`. This is what [#384][pr384] was about.

[pr384]: https://github.com/kubernetes-sigs/node-readiness-controller/pull/384

### What this suggests building

| View | Source | Why |
| --- | --- | --- |
| Cluster counts | metrics rollup | flat in fleet size |
| Held-node list | NRE field selector, limited | server-side filter |
| Rule detail | rule spec | small, and stable across #344 |
| Node drill-down | NRE get | 5 KiB, constant |
| Node lifecycle history | Node events | already emitted, no controller change |

Nothing there needs the per-node fields of `NodeReadinessRule.status`, so the
plugin and #344 do not block each other.

Full writeup with caveats in [docs/design-note.md](docs/design-note.md); raw JSON
in [docs/results/](docs/results/).

## Layout

| Path | What it is |
| --- | --- |
| [`plugin/`](plugin) | The Headlamp plugin. |
| [`lab/`](lab) | `nrc-lab`, the seeding and measurement tool. |
| [`docs/design-note.md`](docs/design-note.md) | The findings, written for the maintainers on #327. |
| [`docs/results/`](docs/results) | Raw measurements at 50, 150 and 500 nodes. |
| [`docs/screenshots/`](docs/screenshots) | Captured against the live 500-node cluster. |

## Running the plugin

```bash
cd plugin
npm install --legacy-peer-deps
npm run build
```

Then point Headlamp at the built plugin. Against a kind cluster:

```bash
kind get kubeconfig --internal --name nrc-lab > /tmp/kubeconfig
mkdir -p /tmp/headlamp-plugins/node-readiness
cp dist/main.js package.json /tmp/headlamp-plugins/node-readiness/

docker run --rm --network kind -p 4466:4466 \
  -v /tmp/headlamp-plugins:/headlamp/plugins:ro \
  -v /tmp/kubeconfig:/headlamp/kubeconfig:ro \
  ghcr.io/headlamp-k8s/headlamp:latest \
  -in-cluster=false -kubeconfig=/headlamp/kubeconfig -plugins-dir=/headlamp/plugins
```

Headlamp serves on <http://127.0.0.1:4466>. The plugin appears as **Node
Readiness** in the sidebar, and its panels are added to every Node detail page.

Tests and typecheck:

```bash
npx tsc --noEmit
npx vitest run -c node_modules/@kinvolk/headlamp-plugin/config/vite.config.mjs

cd ../lab && go test ./...
```

The `headlamp-plugin test` and `headlamp-plugin tsc` wrappers fail on Windows;
calling `vitest` and `tsc` directly does the same work.

## Licence

Apache 2.0, matching both upstream projects.
