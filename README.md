# ride-matching

Study project: an Uber-style rideshare system, small enough to fit on a laptop, yet one that still demands Kafka, Kubernetes, scalability, distributed locking and real system design.

- Simulated cars drive through the real streets of Rio de Janeiro (OSRM + OpenStreetMap) and send GPS every 2 s.
- You operate a control panel (TanStack Start + MapLibre): request rides, accept offers on behalf of the driver and follow everything live.
- Each ride is a Temporal workflow; Postgres decides who gets the driver (fencing token); Kafka carries positions and events.
- Everything runs in a local kind cluster, with Helm, HPA, KEDA, Prometheus, Grafana and OpenTelemetry.

## Where to start

| You are… | Read |
|---|---|
| A human wanting to understand the system | [docs/architecture.html](docs/architecture.html) (open it in the browser) and [docs/architecture.md](docs/architecture.md) |
| An agent about to implement something | [AGENTS.md](AGENTS.md), then [TODO.md](TODO.md), then your task file in `tasks/` |
| Someone who needs an exact format | [docs/contracts/](docs/contracts/) (source of truth for names, payloads, keys and tables) |

## Documentation structure

```
README.md                 this file
AGENTS.md                 rules for agents implementing tasks
TODO.md                   task index, tracks, dependencies and execution order
tasks/                    one detailed specification per task
docs/
  architecture.html       interactive diagram (highlightable flows)
  architecture.md         architecture in text, with the reasoning
  decisions.md            architecture decisions (short ADRs)
  conventions.md          repository layout, Go, tests, observability, Git
  contracts/
    config.md             environment variables, ports, service names
    events.md             envelope and payloads of ride-events and locations
    kafka.md              topics, partitions, keys, consumer groups
    http-api.md           Ride API, Ingest, Gateway (WebSocket), Simulator, admin
    temporal.md           RideWorkflow, Updates, activities, timers
    database.md           SQL schema, seed, critical queries (fence)
    valkey.md             keys, types, TTLs, Lua scripts
```

## Stack

Go 1.27 · Kafka (Redpanda) · Valkey 8 · Temporal · Postgres 16 · TanStack Start (React) · Tailwind CSS · shadcn/ui · MapLibre GL · OSRM · kind · Helm · HPA · KEDA · Prometheus · Grafana · OpenTelemetry · Tempo · Loki · Alloy · k6
