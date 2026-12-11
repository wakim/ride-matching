# -*- mode: Python -*-
# Base do ambiente local. NAO adicione componentes aqui: crie deploy/<...>/Tiltfile e
# adicione o caminho a SUBTILTFILES (a unica edicao permitida para outras tarefas).
#
# Regras para sub-Tiltfiles:
# 1. Cada sub-Tiltfile carrega as extensions que usa (ex.: load('ext://helm_resource', 'helm_resource', 'helm_repo')):
#    include() NAO compartilha simbolos (nem variaveis).
# 2. Caminhos de arquivo dentro de um sub-Tiltfile sao relativos ao seu diretorio;
#    para referenciar a raiz use config.main_dir.
# 3. Nomes de recurso e de helm_repo sao globais: use exatamente os nomes da tabela 3.3 da spec I01;
#    para helm_repo use resource_name='repo-<componente>'.
# 4. Dependencias entre componentes SEMPRE via deps() de deploy/kind/lib/Tiltfile, nunca nomes
#    literais em resource_deps: o componente dono pode ainda nao existir.

allow_k8s_contexts('kind-rm')
update_settings(max_parallel_updates=4, k8s_upsert_timeout_secs=900, suppress_unused_image_warnings=None)

config.define_bool('no-osrm')       # tilt up -- --no-osrm  (pula a preparacao pesada do OSRM)
cfg = config.parse()
# Tilt 0.38: config.parse() so pode ser chamado de um diretorio de Tiltfile por execucao.
# Publicamos o flag para os sub-Tiltfiles via ambiente; deploy/kind/lib/Tiltfile nao chama parse().
os.putenv('RM_NO_OSRM', '1' if cfg.get('no-osrm', False) else '')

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
    'deploy/helm/Tiltfile',             # I06 (servicos Go e panel)
]
for f in SUBTILTFILES:
    if f == 'deploy/osrm/Tiltfile' and cfg.get('no-osrm', False):
        continue
    if os.path.exists(os.path.join(config.main_dir, f)):
        include(f)
