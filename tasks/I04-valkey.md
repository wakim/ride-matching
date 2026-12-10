---
id: I04
title: Valkey
track: infra
status: todo
assignee: ""
depends_on: [I01]
contracts: [valkey.md, config.md]
---

## Contexto

O Valkey 8 guarda o índice GEO de motoristas e passageiros, `last_seen`, os locks de motorista, o estado das corridas em andamento (`trip:*`), o modo por corrida, a config do simulador e a pausa global de debug do worker (`debug:pause_until_ms`, C05) (`docs/contracts/valkey.md`). **Nada nele é fonte da verdade**: perder tudo deixa o sistema mais lento por segundos, nunca incorreto. Por isso: instância única, sem persistência. O teste de caos `make chaos-valkey` reinicia este pod.

## Objetivo

Valkey 8 em `valkey.rm-infra.svc:6379`, sem senha, sem persistência, com exporter Prometheus ao lado e recurso Tilt `valkey`.

## Escopo

**Dentro**

- Manifests próprios (Deployment + Service + ConfigMap) com a imagem oficial `valkey/valkey:8.0`.
- Sidecar `redis_exporter` para métricas.
- `deploy/infra/valkey/Tiltfile`.

**Fora**

- Scripts Lua (F02/B03) e chaves (serviços).
- `PodMonitor` (I07).
- Alvo `make chaos-valkey` (dono: Q01, `CHANGES.md` C26).

## Arquivos

Pode criar/alterar:

- `deploy/infra/valkey/**` (`valkey.yaml`, `Tiltfile`, `README.md` opcional)

## Especificação

Usamos manifests simples, e não o chart Bitnami, porque: (a) o chart Bitnami nomeia o Service `valkey-primary`, e o contrato exige `valkey`; (b) a imagem oficial é a mesma dos testes de integração (`valkey/valkey:8.0`).

### 1. `deploy/infra/valkey/valkey.yaml`

```yaml
apiVersion: v1
kind: ConfigMap
metadata: { name: valkey-config, namespace: rm-infra }
data:
  valkey.conf: |
    bind 0.0.0.0
    port 6379
    protected-mode no
    save ""
    appendonly no
    maxmemory 512mb
    maxmemory-policy noeviction
    lua-time-limit 5000
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: valkey
  namespace: rm-infra
  labels: { app.kubernetes.io/name: valkey, app.kubernetes.io/part-of: ride-matching }
spec:
  replicas: 1
  strategy: { type: Recreate }
  selector: { matchLabels: { app.kubernetes.io/name: valkey } }
  template:
    metadata:
      labels: { app.kubernetes.io/name: valkey, app.kubernetes.io/part-of: ride-matching }
    spec:
      containers:
        - name: valkey
          image: valkey/valkey:8.0
          args: ["valkey-server", "/etc/valkey/valkey.conf"]
          ports: [{ name: valkey, containerPort: 6379 }]
          readinessProbe:
            exec: { command: ["valkey-cli", "ping"] }
            periodSeconds: 5
          livenessProbe:
            tcpSocket: { port: valkey }
            periodSeconds: 10
          resources:
            requests: { cpu: 100m, memory: 128Mi }
            limits:   { cpu: "1",  memory: 640Mi }
          volumeMounts: [{ name: config, mountPath: /etc/valkey }]
        - name: exporter
          image: oliver006/redis_exporter:v1.66.0
          env: [{ name: REDIS_ADDR, value: "redis://localhost:6379" }]
          ports: [{ name: metrics, containerPort: 9121 }]
          resources:
            requests: { cpu: 10m, memory: 32Mi }
            limits:   { cpu: 100m, memory: 64Mi }
      volumes:
        - name: config
          configMap: { name: valkey-config }
---
apiVersion: v1
kind: Service
metadata:
  name: valkey
  namespace: rm-infra
  labels: { app.kubernetes.io/name: valkey }
spec:
  selector: { app.kubernetes.io/name: valkey }
  ports:
    - { name: valkey, port: 6379, targetPort: valkey }
    - { name: metrics, port: 9121, targetPort: metrics }
```

Decisões:

- `maxmemory-policy noeviction`: evicção silenciosa de `lock:*` ou `drivers:all` é pior que erro explícito; com 500 carros o uso real fica em poucos MB.
- `strategy: Recreate`: nunca dois Valkeys ao mesmo tempo (locks duplicados entre instâncias).
- `lua-time-limit`: os scripts do projeto são O(1); o limite só protege contra bugs.

### 2. `deploy/infra/valkey/Tiltfile`

```python
load('../../kind/lib/Tiltfile', 'deps')
k8s_yaml('valkey.yaml')
k8s_resource('valkey', objects=['valkey-config:configmap'],
             resource_deps=deps('namespaces'), labels=['infra'])
```

### 3. Contrato para a I07 (monitoramento)

Pod com label `app.kubernetes.io/name: valkey` e porta `metrics` (9121), path `/metrics`. A I07 cria o `PodMonitor` a partir disso.

### 4. Reinício (caos)

O comando de referência para o teste de caos é `kubectl -n rm-infra rollout restart deploy/valkey`. Documente no `README.md` da pasta; o alvo `make chaos-valkey` é da Q01 (C26).

## Métricas e logs

Exporter expõe, entre outras: `redis_up`, `redis_connected_clients`, `redis_memory_used_bytes`, `redis_commands_processed_total`, `redis_keyspace_hits_total`. Não há métricas `rm_*` nesta tarefa.

## Critérios de aceite

- [ ] `tilt up` deixa `valkey` verde.
- [ ] `kubectl -n rm-infra exec deploy/valkey -c valkey -- valkey-cli ping` → `PONG`.
- [ ] `valkey-cli CONFIG GET save` → vazio; `CONFIG GET appendonly` → `no`; `CONFIG GET maxmemory-policy` → `noeviction`.
- [ ] De um pod em `rm`: `kubectl run -n rm vk --rm -it --image=valkey/valkey:8.0 -- valkey-cli -h valkey.rm-infra.svc -p 6379 GEOADD drivers:all -43.17 -22.90 1` funciona.
- [ ] `kubectl -n rm-infra port-forward svc/valkey 9121` e `curl localhost:9121/metrics | grep redis_up` → `redis_up 1`.
- [ ] `kubectl -n rm-infra rollout restart deploy/valkey` → pod novo pronto em < 30 s e `DBSIZE` = 0 (sem persistência).

## Como testar

```bash
make up
kubectl -n rm-infra get deploy,svc,pods -l app.kubernetes.io/name=valkey
kubectl -n rm-infra exec deploy/valkey -c valkey -- valkey-cli ping
kubectl -n rm-infra exec deploy/valkey -c valkey -- valkey-cli CONFIG GET maxmemory-policy
kubectl -n rm-infra rollout restart deploy/valkey && kubectl -n rm-infra rollout status deploy/valkey
```

## Armadilhas

- **`protected-mode`** ligado (padrão quando não há senha e `bind` amplo) recusa conexões externas; precisa `protected-mode no`.
- **Imagem e argumentos**: a imagem oficial usa `valkey-server` como binário; passar só o caminho do conf sem o binário falha em algumas tags.
- **Persistência acidental**: sem `save ""`, o Valkey faz RDB por padrão; sem volume, isso só gasta CPU, mas confunde o teste de "restart perde tudo".
- **Readiness com `valkey-cli`**: existe na imagem oficial; não troque por imagem `-alpine` sem conferir.

## Notas do implementador

