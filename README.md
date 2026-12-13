# ride-matching

Study project: an Uber-style rideshare system, small enough to fit on a laptop, yet one that still demands Kafka, Kubernetes, scalability, distributed locking and real system design.

- Simulated cars drive through the real streets of Rio de Janeiro (OSRM + OpenStreetMap) and send GPS every 2 s.
- You operate a control panel (TanStack Start + MapLibre): request rides, accept offers on behalf of the driver and follow everything live.
- Each ride is a Temporal workflow; Postgres decides who gets the driver (fencing token); Kafka carries positions and events.
- Everything runs in a local kind cluster, with Helm, HPA, KEDA, Prometheus, Grafana and OpenTelemetry.

## Demo

An 81-second walkthrough of the features, with PT/EN subtitles: [full video](docs/demo/ride-matching-demo.mp4) ([EN subtitles](docs/demo/ride-matching-demo.en.srt), [PT subtitles](docs/demo/ride-matching-demo.pt.srt)).

[![Demo preview](docs/demo/preview.gif)](docs/demo/ride-matching-demo.mp4)

| Time | Scene |
|---|---|
| 00:00 | Title |
| 00:04 | Live map: the simulated fleet moving through Rio |
| 00:12 | Requesting a ride from the panel |
| 00:21 | Matching: rounds, candidates and offers |
| 00:25 | The offer arriving in real time, with countdown |
| 00:32 | Accepting: fencing token, one driver wins |
| 00:38 | Ride in progress: pickup, trip, completion |
| 00:44 | The simulator driving cars and passengers |
| 00:51 | Scenarios and tests (invariants) |
| 00:56 | Architecture overview |
| 01:03 | Metrics in Grafana |
| 01:07 | Events in Redpanda Console |
| 01:11 | Workflows in the Temporal UI |
| 01:16 | Closing |

## Where to start

| You are… | Read |
|---|---|
| A human wanting to understand the system | [docs/architecture.html](docs/architecture.html) (open it in the browser) and [docs/architecture.md](docs/architecture.md) |
| An agent about to implement something | [AGENTS.md](AGENTS.md), then [TODO.md](TODO.md), then your task file in `tasks/` |
| Someone who needs an exact format | [docs/contracts/](docs/contracts/) (source of truth for names, payloads, keys and tables) |
| Someone who just wants to see it | [docs/demo/ride-matching-demo.mp4](docs/demo/ride-matching-demo.mp4) |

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
  demo/
    ride-matching-demo.mp4  walkthrough of the features, 81 s, PT/EN subtitles
    ride-matching-demo.en.srt
    ride-matching-demo.pt.srt
    preview.gif             short animated preview embedded in this README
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

Go 1.27 · Kafka (Redpanda) · Valkey 9 · Temporal · Postgres 19 · TanStack Start (React) · Tailwind CSS · shadcn/ui · MapLibre GL · OSRM · kind · Helm · HPA · KEDA · Prometheus · Grafana · OpenTelemetry · Tempo · Loki · Alloy · k6
