---
id: I09
title: OSRM com o mapa do Rio
track: infra
status: todo
assignee: ""
depends_on: [I01]
contracts: [config.md]
---

## Contexto

O simulador (B11/B12) move os carros por ruas reais do Rio: pede rotas (`/route`) e encaixa pontos sorteados na malha viária (`/nearest`) ao OSRM, em `http://osrm.rm.svc:5000` (`OSRM_URL`, `config.md`). O grafo vem do OpenStreetMap: baixamos o extrato da região Sudeste do Geofabrik, recortamos pela bounding box do Rio e pré-processamos com o algoritmo MLD. O preparo é pesado (download de ~1 GB, alguns minutos de CPU) e deve rodar **uma vez** por cluster, guardado num PVC.

## Objetivo

Job `osrm-prep` que gera `rio.osrm*` num PVC de forma idempotente, Deployment `osrm` servindo `osrm-routed` na porta 5000 em `rm`, Service `osrm`, port-forward `localhost:5000`, e smoke tests de `/route` e `/nearest` entre pontos do Rio.

## Escopo

**Dentro**

- PVC `osrm-data`, Job `osrm-prep`, Deployment e Service `osrm`.
- Script de preparo (download, recorte com `osmium`, `osrm-extract`, `osrm-partition`, `osrm-customize`).
- Readiness e smoke test.
- `deploy/osrm/Tiltfile` com os recursos `osrm-prep` e `osrm` (pulável com `tilt up -- --no-osrm`, I01).

**Fora**

- Cliente OSRM em Go (B11).
- Atualização periódica do mapa.

## Arquivos

Pode criar/alterar:

- `deploy/osrm/**` (`pvc.yaml`, `prep-job.yaml`, `prep.sh` em ConfigMap, `osrm.yaml`, `smoke.sh`, `Tiltfile`, `README.md` opcional)

## Especificação

### 1. Constantes

| Item | Valor |
|---|---|
| Extrato | `https://download.geofabrik.de/south-america/brazil/sudeste-latest.osm.pbf` (env `OSRM_PBF_URL`, sobrescrevível) |
| Bounding box (osmium: `minLng,minLat,maxLng,maxLat`) | `-43.80,-23.08,-43.09,-22.74` (`config.md#região-do-mapa`) |
| Perfil | `/opt/car.lua` (incluso na imagem) |
| Imagem OSRM | `ghcr.io/project-osrm/osrm-backend:v5.27.1` |
| Imagem osmium | `debian:bookworm-slim` + `apt-get install -y osmium-tool curl ca-certificates` |
| Arquivos no PVC | `/data/rio.osm.pbf`, `/data/rio.osrm*`, marcador `/data/READY` (contém a bbox e a data) |
| Namespace | `rm` (`osrm.rm.svc:5000`) |

### 2. `pvc.yaml`

`PersistentVolumeClaim osrm-data`, `ReadWriteOnce`, `5Gi`, storageClass padrão do kind (`standard`, local-path).

### 3. `prep-job.yaml` (Job `osrm-prep`)

Encadeado com `initContainers` (cada etapa numa imagem adequada), todos montando `osrm-data` em `/data`; o container final só confirma.

```yaml
apiVersion: batch/v1
kind: Job
metadata: { name: osrm-prep, namespace: rm, labels: { app.kubernetes.io/name: osrm-prep } }
spec:
  backoffLimit: 3
  template:
    spec:
      restartPolicy: OnFailure
      volumes:
        - { name: data, persistentVolumeClaim: { claimName: osrm-data } }
        - { name: scripts, configMap: { name: osrm-scripts, defaultMode: 0755 } }
      initContainers:
        - name: download-and-clip
          image: debian:bookworm-slim
          command: ["/scripts/prep.sh", "clip"]
          env:
            - { name: OSRM_PBF_URL, value: "https://download.geofabrik.de/south-america/brazil/sudeste-latest.osm.pbf" }
            - { name: OSRM_BBOX, value: "-43.80,-23.08,-43.09,-22.74" }
          resources: { requests: { cpu: 500m, memory: 512Mi }, limits: { memory: 2Gi } }
          volumeMounts: [{ name: data, mountPath: /data }, { name: scripts, mountPath: /scripts }]
        - name: osrm-process
          image: ghcr.io/project-osrm/osrm-backend:v5.27.1
          command: ["/scripts/prep.sh", "osrm"]
          resources: { requests: { cpu: "1", memory: 1Gi }, limits: { memory: 4Gi } }
          volumeMounts: [{ name: data, mountPath: /data }, { name: scripts, mountPath: /scripts }]
      containers:
        - name: done
          image: debian:bookworm-slim
          command: ["sh", "-c", "cat /data/READY && ls -lh /data"]
          volumeMounts: [{ name: data, mountPath: /data }]
```

`prep.sh` (no ConfigMap `osrm-scripts`, gerado a partir de `deploy/osrm/prep.sh`):

```bash
#!/bin/sh
set -eu
cd /data
if [ -f READY ] && grep -q "bbox=" READY; then
  echo "já preparado:"; cat READY; exit 0          # idempotente: não refaz
fi
case "$1" in
  clip)
    apt-get update -qq && apt-get install -y -qq osmium-tool curl ca-certificates >/dev/null
    [ -s sudeste.osm.pbf ] || curl -fL --retry 5 -o sudeste.osm.pbf.part "$OSRM_PBF_URL" && mv sudeste.osm.pbf.part sudeste.osm.pbf
    osmium extract --strategy=complete_ways -b "$OSRM_BBOX" sudeste.osm.pbf -o rio.osm.pbf --overwrite
    rm -f sudeste.osm.pbf                           # libera ~1 GB
    echo "bbox=$OSRM_BBOX" > CLIPPED ;;
  osrm)
    [ -s rio.osm.pbf ] || { echo "rio.osm.pbf ausente"; exit 1; }
    osrm-extract -p /opt/car.lua rio.osm.pbf
    osrm-partition rio.osrm
    osrm-customize rio.osrm
    { cat CLIPPED; echo "profile=car algo=mld"; date -u +%FT%TZ; } > READY ;;
esac
```

(Corrija a precedência do `||`/`&&` no download com chaves `{ ...; }`; o esqueleto é ilustrativo.) Regras: download para `.part` e `mv` (download interrompido não deixa arquivo "válido"); recorte e processamento só se `READY` não existir; para forçar refazer, apagar o PVC.

### 4. `osrm.yaml` (Deployment + Service)

```yaml
apiVersion: apps/v1
kind: Deployment
metadata: { name: osrm, namespace: rm, labels: { app.kubernetes.io/name: osrm, service: osrm } }
spec:
  replicas: 1
  strategy: { type: Recreate }            # PVC RWO
  selector: { matchLabels: { app.kubernetes.io/name: osrm } }
  template:
    metadata: { labels: { app.kubernetes.io/name: osrm, service: osrm } }
    spec:
      volumes: [{ name: data, persistentVolumeClaim: { claimName: osrm-data, readOnly: true } }]
      initContainers:
        - name: wait-ready
          image: busybox:1.36
          command: ["sh", "-c", "until [ -f /data/READY ]; do echo aguardando osrm-prep; sleep 5; done"]
          volumeMounts: [{ name: data, mountPath: /data }]
      containers:
        - name: osrm
          image: ghcr.io/project-osrm/osrm-backend:v5.27.1
          args: ["osrm-routed", "--algorithm", "mld", "--max-table-size", "1000", "--port", "5000", "/data/rio.osrm"]
          ports: [{ name: http, containerPort: 5000 }]
          readinessProbe:
            httpGet: { path: "/nearest/v1/driving/-43.1729,-22.9068?number=1", port: http }
            initialDelaySeconds: 5
            periodSeconds: 10
          livenessProbe:
            tcpSocket: { port: http }
            periodSeconds: 20
          resources:
            requests: { cpu: 100m, memory: 256Mi }
            limits:   { cpu: "2",  memory: 1Gi }
          volumeMounts: [{ name: data, mountPath: /data, readOnly: true }]
---
apiVersion: v1
kind: Service
metadata: { name: osrm, namespace: rm, labels: { app.kubernetes.io/name: osrm } }
spec:
  selector: { app.kubernetes.io/name: osrm }
  ports: [{ name: http, port: 5000, targetPort: http }]
```

### 5. `smoke.sh`

Usa `BASE=${BASE:-http://localhost:5000}` e `curl` + `jq`; sai ≠ 0 em falha:

```bash
# Centro → Copacabana (lng,lat)
curl -fsS "$BASE/route/v1/driving/-43.1780,-22.9035;-43.1822,-22.9711?overview=false" \
  | jq -e '.code == "Ok" and .routes[0].distance > 5000 and .routes[0].distance < 15000'
# Barra → Galeão (rota longa, cruza a cidade)
curl -fsS "$BASE/route/v1/driving/-43.3659,-23.0004;-43.2506,-22.8100?overview=false" \
  | jq -e '.code == "Ok" and .routes[0].distance > 20000'
# nearest em Copacabana encaixa a menos de 200 m
curl -fsS "$BASE/nearest/v1/driving/-43.1822,-22.9711?number=1" \
  | jq -e '.code == "Ok" and .waypoints[0].distance < 200'
# ponto fora da bbox (São Paulo) não deve ter rota
curl -sS "$BASE/route/v1/driving/-46.63,-23.55;-46.60,-23.56" | jq -e '.code != "Ok"'
echo "osrm smoke OK"
```

### 6. `deploy/osrm/Tiltfile`

```python
load('../kind/lib/Tiltfile', 'deps')

configmap_yaml = local('kubectl create configmap osrm-scripts -n rm --from-file=prep.sh=prep.sh --dry-run=client -o yaml', quiet=True)
k8s_yaml(configmap_yaml)
k8s_yaml(['pvc.yaml', 'prep-job.yaml', 'osrm.yaml'])
k8s_resource('osrm-prep', objects=['osrm-data:persistentvolumeclaim', 'osrm-scripts:configmap'],
             resource_deps=deps('namespaces'), labels=['osrm'])
k8s_resource('osrm', port_forwards=['5000:5000'], resource_deps=['osrm-prep'], labels=['osrm'])
local_resource('osrm-smoke', cmd='bash smoke.sh', resource_deps=['osrm'],
               trigger_mode=TRIGGER_MODE_MANUAL, auto_init=False, labels=['osrm'])
```

## Métricas e logs

OSRM não expõe Prometheus. Os logs do Job devem mostrar, em ordem: tamanho do download, tamanho de `rio.osm.pbf`, saída de `osrm-extract/partition/customize`, conteúdo de `READY`. O simulador (B11) mede a latência do lado cliente.

## Critérios de aceite

- [ ] Primeiro `tilt up`: `osrm-prep` conclui (registre o tempo nas notas) e `osrm` fica `Ready`.
- [ ] `kubectl -n rm logs job/osrm-prep -c done` mostra `READY` com a bbox `-43.80,-23.08,-43.09,-22.74` e arquivos `rio.osrm.*` (incluindo `.mldgr`, `.cell_metrics`).
- [ ] `bash deploy/osrm/smoke.sh` (com o port-forward 5000 ativo) imprime `osrm smoke OK`.
- [ ] De dentro do cluster: `kubectl run -n rm c --rm -it --image=curlimages/curl -- curl -s "http://osrm.rm.svc:5000/nearest/v1/driving/-43.1729,-22.9068"` → `"code":"Ok"`.
- [ ] Re-disparar o Job (`tilt trigger osrm-prep`) termina em segundos com "já preparado" (idempotência), sem novo download.
- [ ] Reiniciar o Deployment (`kubectl -n rm rollout restart deploy/osrm`) volta a `Ready` em < 30 s.
- [ ] `tilt up -- --no-osrm` não cria nenhum recurso de OSRM.

## Como testar

```bash
make up
kubectl -n rm get job osrm-prep pvc osrm-data deploy/osrm svc/osrm
kubectl -n rm logs job/osrm-prep --all-containers --prefix | tail -50
bash deploy/osrm/smoke.sh
tilt trigger osrm-smoke
```

## Armadilhas

- **Ordem lng,lat**: o OSRM e o `osmium -b` usam `longitude,latitude`; o contrato do projeto escreve hotspots como `lat,lng`. Inverter dá "NoSegment" ou rotas no oceano.
- **Disco e memória**: o Sudeste tem ~1 GB; o PVC de 5 Gi só basta porque o `.pbf` grande é apagado após o recorte. `osrm-extract` no recorte do Rio usa ~1–2 GB de RAM; com `limits` menores, OOMKilled.
- **`--strategy=complete_ways`** evita vias cortadas na borda da bbox (rotas que saem e voltam).
- **Algoritmo**: `osrm-partition` + `osrm-customize` exigem `--algorithm mld` no `osrm-routed`; com o padrão (`CH`), ele recusa os arquivos.
- **Download no Job**: o Geofabrik limita downloads abusivos; nunca baixe em loop (`backoffLimit: 3` e marcador `READY`).
- **PVC RWO + Job + Deployment**: no kind de nó único funciona porque estão no mesmo nó; o Deployment monta somente leitura e só sobe após `READY`.
- **Tilt e Jobs**: Job completo fica verde; mudar o `prep-job.yaml` recria o Job, que é idempotente graças ao `READY`.

## Notas do implementador

