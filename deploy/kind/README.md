# Ambiente local (kind + Tilt)

- Cluster: `rm` (contexto `kind-rm`), node `kindest/node:v1.31.4`, sem registry local e sem extraPortMappings.
- `make up` cria o cluster se necessário, aplica os namespaces e abre a UI do Tilt; `make up-ci` faz o mesmo em modo batch; `make down` remove tudo.
- `tilt up -- --no-osrm` pula `deploy/osrm/Tiltfile`. O flag é propagado aos sub-Tiltfiles pela variável `RM_NO_OSRM` (o Tilt 0.38 limita `config.parse()` a um diretório de Tiltfile por execução).
- Namespaces: `rm` (serviços, OSRM, panel), `rm-infra` (Redpanda, Valkey, Postgres, Temporal, KEDA), `rm-obs` (Prometheus, Grafana, Tempo, OTel Collector).
- Port-forwards do Tilt (contrato `docs/contracts/config.md`): Postgres `15432:5432`, Temporal UI `8233:8080`, Grafana `3001:3000`, OSRM `5000:5000`, ingest `18081`, rideapi `18082`, gateway `18083`, simulator `18084`, worker `18085`, panel `3000`. Kafka não tem port-forward: use `kubectl -n rm-infra exec <redpanda-0> -- rpk ...`.
- Recomendação: ≥ 6 CPUs e ≥ 12 GB de RAM para Docker/Podman.
- Novos componentes: crie `deploy/<...>/Tiltfile` e adicione o caminho em `SUBTILTFILES` no `Tiltfile` raiz; use `deps()` da biblioteca em `deploy/kind/lib/Tiltfile` para declarar dependências.
