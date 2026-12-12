# KEDA and ScaledObjects

Install resources for task I08, included by the root `Tiltfile` from `deploy/infra/keda/Tiltfile`.

| Tilt resource | What | Namespace |
|---|---|---|
| `metrics-server` | `metrics-server/metrics-server` chart 3.13.1 (app 0.8.1, supports k8s 1.31), `--kubelet-insecure-tls` | `kube-system` |
| `keda` | `kedacore/keda` chart 2.18.3 (supports k8s 1.31) | `rm-infra` |
| `scaling` | `ScaledObject` `processor` and `worker` (`deploy/helm/scaling/`) | `rm` |

- `processor`: Kafka trigger, consumer group `processor`, topic `locations`, `lagThreshold 1000`, min 1, max 12.
- `worker`: Temporal trigger, endpoint `temporal-frontend.rm-infra.svc:7233`, namespace `default`, task queue `ride`, `targetQueueSize 20`, min 1, max 6.

Numbers come from `docs/contracts/config.md#scaling-keda-and-hpa` (C25); topic/group names from `docs/contracts/kafka.md` and task queue from `docs/contracts/temporal.md`.

The Temporal scaler (KEDA >= 2.17) is Plan A. If the Temporal server does not expose backlog statistics, switch the worker trigger to the Prometheus fallback described in the task file.

KEDA creates `keda-hpa-processor` and `keda-hpa-worker`; never enable `hpa.enabled` for those services in the I06 chart.
