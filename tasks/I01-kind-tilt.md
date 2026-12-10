---
id: I01
title: Cluster kind, namespaces, Tiltfile base, alvos make up/down
track: infra
status: todo
assignee: ""
depends_on: [F01]
contracts: [config.md]
---

## Contexto

Todo o ambiente local roda num cluster kind gerenciado pelo Tilt (`README.md`, `docs/conventions.md#imagens-e-deploy`). Esta tarefa cria a **base** sobre a qual as tarefas I02–I09 vão trabalhar **em paralelo**. O ponto central é a estrutura do `Tiltfile`: cada componente tem o seu próprio `Tiltfile` em `deploy/...` e o `Tiltfile` da raiz apenas os inclui. Assim, nenhuma tarefa de infra edita o arquivo da raiz e não há conflito de merge.

## Objetivo

`make up` cria (se necessário) o cluster kind `rm`, aplica os namespaces `rm`, `rm-infra`, `rm-obs` e sobe o Tilt, que inclui automaticamente os `Tiltfile` de componentes que existirem; `make down` desfaz tudo.

## Escopo

**Dentro**

- `deploy/kind/kind-config.yaml` (cluster `rm`).
- `deploy/kind/namespaces.yaml`.
- `deploy/kind/lib/Tiltfile`: biblioteca Starlark com a tabela de recursos e o helper `deps()`.
- `Tiltfile` da raiz com a lista fixa de sub-Tiltfiles.
- Alvos `up`, `down` (e auxiliares `up-ci`, `cluster`, `cluster-delete`) no `Makefile`, substituindo os stubs da F01.

**Fora**

- Conteúdo de qualquer componente (Redpanda, Postgres…): cada I0x cria o seu `Tiltfile`.
- Builds e deploy dos serviços Go (I06, em `deploy/helm/Tiltfile`).
- `make e2e` e `make chaos-*` (ambos da Q01, `CHANGES.md` C26).

## Arquivos

Pode criar/alterar:

- `deploy/kind/**` (`kind-config.yaml`, `namespaces.yaml`, `lib/Tiltfile`, `README.md` opcional dentro da pasta)
- `Tiltfile`
- `Makefile`: apenas os alvos `up`, `down` e novos alvos auxiliares de cluster

## Especificação

### 1. `deploy/kind/kind-config.yaml`

```yaml
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
name: rm
nodes:
  - role: control-plane
    image: kindest/node:v1.31.4   # fixe uma imagem 1.30–1.32 suportada pela versão do kind instalada
    kubeadmConfigPatches:
      - |
        kind: KubeletConfiguration
        maxPods: 200
```

- Nó único basta. Contexto resultante: `kind-rm`.
- **Sem `extraPortMappings`**: todo acesso do host é por port-forward do Tilt (tabela abaixo). Se no futuro alguém precisar de Ingress, adiciona 80/443; não é escopo.
- Recursos do Docker recomendados: ≥ 6 CPUs e ≥ 12 GB de RAM (Redpanda, Temporal, kube-prometheus-stack e o preparo do OSRM somados). Documente em comentário no topo do arquivo.
- Sem registry local: o Tilt detecta kind e carrega as imagens com `kind load`. (Opcional: `ctlptl` com registry; se fizer, documente e mantenha `make up` funcionando sem ele.)

### 2. `deploy/kind/namespaces.yaml`

Três `Namespace`: `rm` (serviços do projeto, OSRM, painel), `rm-infra` (Redpanda, Valkey, Postgres, Temporal, KEDA), `rm-obs` (Prometheus, Grafana, Tempo, OTel Collector). Label `app.kubernetes.io/part-of: ride-matching` em todos.

### 3. Estrutura do Tilt

#### 3.1 `Tiltfile` (raiz)

```python
# -*- mode: Python -*-
# Base do ambiente local. NÃO adicione componentes aqui: crie deploy/<...>/Tiltfile
# e acrescente o caminho em SUBTILTFILES (única edição permitida a outras tarefas).
allow_k8s_contexts('kind-rm')
update_settings(max_parallel_updates=4, k8s_upsert_timeout_secs=900, suppress_unused_image_warnings=None)

config.define_bool('no-osrm')       # tilt up -- --no-osrm  (pula o preparo pesado do OSRM)
cfg = config.parse()

k8s_yaml('deploy/kind/namespaces.yaml')
k8s_resource(new_name='namespaces',
             objects=['rm:namespace', 'rm-infra:namespace', 'rm-obs:namespace'],
             labels=['base'])

SUBTILTFILES = [
    'deploy/infra/redpanda/Tiltfile',   # I02
    'deploy/infra/postgres/Tiltfile',   # I03
    'deploy/infra/valkey/Tiltfile',     # I04
    'deploy/infra/temporal/Tiltfile',   # I05
    'deploy/observability/Tiltfile',    # I07
    'deploy/infra/keda/Tiltfile',       # I08 (KEDA, metrics-server, ScaledObjects)
    'deploy/osrm/Tiltfile',             # I09
    'deploy/helm/Tiltfile',             # I06 (serviços Go e painel)
]
for f in SUBTILTFILES:
    if f == 'deploy/osrm/Tiltfile' and cfg.get('no-osrm', False):
        continue
    if os.path.exists(f):
        include(f)
```

Regras para os sub-Tiltfiles (documente no topo do `Tiltfile` da raiz e em `deploy/kind/lib/Tiltfile`):

1. Cada sub-Tiltfile carrega por conta própria as extensões de que precisa (`load('ext://helm_resource', 'helm_resource', 'helm_repo')`); `include()` não compartilha símbolos.
2. Caminhos de arquivo dentro de um sub-Tiltfile são relativos ao **diretório dele**. Para referenciar a raiz, use `config.main_dir`.
3. Nomes de recurso e de `helm_repo` são **globais**: use exatamente os nomes da tabela 3.3; para `helm_repo`, use `resource_name='repo-<componente>'`.
4. Dependências entre componentes **sempre** por `deps(...)` (abaixo), nunca nomes literais em `resource_deps`, porque o componente pode ainda não existir.

#### 3.2 `deploy/kind/lib/Tiltfile`

```python
# Biblioteca compartilhada. Uso num sub-Tiltfile:
#   load('../../kind/lib/Tiltfile', 'deps', 'RESOURCE_OWNERS')   # caminho relativo ao sub-Tiltfile
RESOURCE_OWNERS = {
    'namespaces':      'Tiltfile',
    'redpanda':        'deploy/infra/redpanda/Tiltfile',
    'redpanda-topics': 'deploy/infra/redpanda/Tiltfile',
    'postgres':        'deploy/infra/postgres/Tiltfile',
    'migrate':         'deploy/infra/postgres/Tiltfile',
    'valkey':          'deploy/infra/valkey/Tiltfile',
    'temporal':        'deploy/infra/temporal/Tiltfile',
    'kps':             'deploy/observability/Tiltfile',
    'tempo':           'deploy/observability/Tiltfile',
    'otel-collector':  'deploy/observability/Tiltfile',
    'obs-extras':      'deploy/observability/Tiltfile',
    'metrics-server':  'deploy/infra/keda/Tiltfile',
    'keda':            'deploy/infra/keda/Tiltfile',
    'scaling':         'deploy/infra/keda/Tiltfile',
    'osrm-prep':       'deploy/osrm/Tiltfile',
    'osrm':            'deploy/osrm/Tiltfile',
}

def _enabled(owner):
    if owner == 'deploy/osrm/Tiltfile' and config.parse().get('no-osrm', False):
        return False
    return os.path.exists(os.path.join(config.main_dir, owner))

def deps(*names):
    """Filtra para os recursos cujo Tiltfile dono existe. Nome desconhecido = erro."""
    out = []
    for n in names:
        if n not in RESOURCE_OWNERS:
            fail('deps(): recurso desconhecido %s; adicione em deploy/kind/lib/Tiltfile' % n)
        if _enabled(RESOURCE_OWNERS[n]):
            out.append(n)
    return out
```

Se `config.parse()` não puder ser chamado de dentro de um arquivo carregado com `load()` (depende da versão do Tilt), troque por um parâmetro `deps(*names, skip_osrm=False)` e documente; o critério é: `deps('osrm')` devolve `[]` quando `--no-osrm`.

#### 3.3 Tabela de nomes de recursos Tilt (contrato entre I01–I09)

| Recurso | Dono | Namespace | Port-forward | Label Tilt |
|---|---|---|---|---|
| `namespaces` | I01 | — | — | `base` |
| `redpanda`, `redpanda-topics` | I02 | rm-infra | — | `infra` |
| `postgres`, `migrate` | I03 | rm-infra / rm | `15432:5432` (Postgres, `config.md`, C25) | `infra` |
| `valkey` | I04 | rm-infra | — | `infra` |
| `temporal` | I05 | rm-infra | `8233:8080` (UI) | `infra` |
| `kps`, `tempo`, `otel-collector`, `obs-extras` | I07 | rm-obs | `3001:3000` (Grafana, no `kps`) | `obs` |
| `metrics-server`, `keda`, `scaling` | I08 (inclusive `metrics-server`, C26) | kube-system / rm-infra / rm | — | `scaling` |
| `osrm-prep`, `osrm` | I09 | rm | `5000:5000` | `osrm` |
| `ingest`, `processor`, `rideapi`, `worker`, `relay`, `gateway`, `simulator`, `panel` | I06 | rm | ver `config.md` (18081–18085, 3000) | `services` |

Kafka não tem port-forward: o broker anuncia o endereço interno, então a leitura a partir do host é por `kubectl -n rm-infra exec <redpanda-0> -- rpk …` (`config.md`, C25).

### 4. `Makefile`

Substituir os stubs `up`/`down` da F01:

```make
KIND_CLUSTER ?= rm

cluster:
	@kind get clusters | grep -qx '$(KIND_CLUSTER)' || kind create cluster --config deploy/kind/kind-config.yaml
	@kubectl config use-context kind-$(KIND_CLUSTER)

up: cluster
	tilt up

up-ci: cluster            # sobe tudo e sai com 0 quando todos os recursos estão prontos
	tilt ci --timeout 45m

down:
	-tilt down
	kind delete cluster --name $(KIND_CLUSTER)

cluster-delete:
	kind delete cluster --name $(KIND_CLUSTER)
```

`e2e` continua stub (Q01). Acrescente `.PHONY` para os novos alvos.

## Métricas e logs

Nenhuma métrica. O Tilt deve mostrar o recurso `namespaces` verde e, sem nenhum componente criado ainda, nada mais (sem erros).

## Critérios de aceite

- [ ] `make up` num Docker limpo cria o cluster `kind-rm` e abre o Tilt sem erros de Tiltfile; `make up` rodado de novo reaproveita o cluster.
- [ ] `kubectl get ns rm rm-infra rm-obs` lista os três namespaces.
- [ ] `make up-ci` termina com código 0 quando só existem os arquivos desta tarefa.
- [ ] Teste do mecanismo de inclusão: criar localmente (sem commitar) `deploy/infra/valkey/Tiltfile` com `load('../../kind/lib/Tiltfile', 'deps'); print(deps('postgres', 'valkey'))` e um `k8s_yaml` qualquer; o Tilt inclui o arquivo e imprime `['valkey']` (postgres ainda não existe). Remover depois.
- [ ] `deps('nao-existe')` falha com mensagem clara.
- [ ] `tilt up -- --no-osrm` não inclui `deploy/osrm/Tiltfile` e `deps('osrm')` devolve `[]`.
- [ ] `make down` remove o cluster (`kind get clusters` não lista `rm`).
- [ ] Comentário no topo do `Tiltfile` explica as 4 regras para sub-Tiltfiles.

## Como testar

```bash
make up            # Ctrl+C para sair da UI; o cluster continua
kubectl --context kind-rm get ns
make up-ci
make down
kind get clusters
```

## Armadilhas

- **`include()` não compartilha variáveis** e cada arquivo incluído roda no seu diretório; por isso a biblioteca é carregada com `load()` por caminho relativo e usa `config.main_dir` para checar existência.
- **`config.parse()` só pode ser chamado uma vez em algumas versões**; se o Tilt reclamar, passe o valor por parâmetro (ver 3.2).
- **Recurso em `resource_deps` que não existe** derruba o Tiltfile inteiro; daí o `deps()`.
- **`allow_k8s_contexts`**: sem ele o Tilt recusa contextos não-locais; com nome errado, recusa o kind. O contexto é `kind-rm`.
- **Windows**: `make` deve rodar em Git Bash/WSL; `grep -qx` existe no Git Bash. Não use sintaxe do cmd.
- **Imagem do nó**: a imagem `kindest/node` precisa ser compatível com a versão do binário `kind`; confira a tabela de releases do kind e fixe.

## Notas do implementador

