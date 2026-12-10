# Mudanças nos contratos

Registro das decisões tomadas depois da primeira versão dos contratos. Cada item já está aplicado no contrato indicado; este arquivo existe para quem escreveu ou leu uma tarefa antes da mudança.

## Rodada 2 (lacunas apontadas ao detalhar as tarefas)

| # | Decisão | Contratos |
|---|---|---|
| C01 | **Id da oferta** passa a ser `<ride_id>:<seq>`, com `seq` sequencial por corrida (1, 2, 3…), independente da rodada de busca. `offers` ganha a coluna `seq` e `UNIQUE (ride_id, seq)`; `round` continua existindo (só escolhe o raio). | database, events, temporal |
| C02 | `FindCandidates` devolve `DistanceM`; `ReserveDriver` recebe `{RideID, DriverID, Round, Seq, ExpiresAt, DistanceM}` e usa esse valor em `DriverOffered.distance_m`. | temporal, events |
| C03 | Subestados de `MATCHING`: `SEARCHING`, `OFFERING`, `CONFIRMING`, `EXPIRING`. O validator de `answer-offer` exige `Sub == OFFERING` **e** nenhum cancelamento pedido. O loop muda para `EXPIRING` de forma síncrona antes de chamar `ExpireOffer`. | temporal |
| C04 | Resultado `LOST` (fence perdido no `ConfirmRide`): o workflow chama `ExpireOffer` para marcar a oferta `EXPIRED` (a soltura do motorista afeta 0 linhas, o que é esperado). | temporal |
| C05 | **Pausa de debug** vira global: `POST /debug/pause {"seconds": 35}` grava `debug:pause_until_ms` no Valkey; todo pod do worker consulta essa chave. O ponto de pausa é **dentro do `ReserveDriver`, depois de adquirir o lock e antes do `UPDATE` no Postgres**. `ReserveDriver` tem `StartToCloseTimeout 60s`. Padrão de 35 s (> `LOCK_TTL_MS` de 30 s), máximo 60 s. Demonstra que o lock expira, outra corrida reserva pelo Postgres e a escrita atrasada recebe `ErrDriverTaken`. | temporal, valkey, http-api |
| C06 | `RideState` (Query) não tem mais `Version`. | temporal |
| C07 | Erro de activity não retentável `ErrInvalidState` para transições impossíveis no banco. | temporal |
| C08 | Handler de `complete` responde depois do `CompleteRide` (status `COMPLETED` e tarifa gravados). `ChargePayment` roda no corpo principal do workflow, depois. | temporal |
| C09 | Sem candidatos numa rodada: o workflow espera `RoundBackoff = 3 s / TIME_WARP` antes da próxima. | temporal |
| C10 | `rides.status` fica `REQUESTED` até a primeira oferta; `ReserveDriver` muda para `MATCHING`. | database, temporal |
| C11 | Modo da corrida passa pelo workflow: `PUT /v1/rides/{id}/mode` envia o Update `set-mode`; a activity `SetMode` grava `rides.mode`, `ride:{id}:mode` no Valkey e o evento `RideModeChanged`. A Ride API não escreve mais em `rides`. | http-api, temporal, events, database |
| C12 | Campos opcionais são **omitidos** quando ausentes (`omitempty`), nunca `null`. | events, http-api |
| C13 | Outbox ganha `traceparent text NULL`; `occurred_at` do envelope = `outbox.created_at`. | database, events |
| C14 | O Processor só roda a lógica de corrida para `kind = driver`. Posições de passageiro com `ride_id` alimentam só o GEO. | events, valkey |
| C15 | `apply_trip_position.lua`: a ordem das checagens é hash ausente → `seq` antigo → fase. Item com fase anterior à do hash (`pickup` quando o hash está em `trip`) devolve `-1`. A inicialização limpa `last_*`. | valkey |
| C16 | Processor diante da resposta do Update: sucesso ou `invalid_state` → marca `*_acked`; workflow inexistente (`NotFound`) → marca `*_acked` e loga; `too_far` → não marca, tenta de novo na próxima posição; modo `manual` → não envia nem marca. Outros erros: retry com backoff antes de commitar o offset. Espera do Update: `WaitForStage: Completed`. | valkey, temporal |
| C17 | `complete` manual sem `trip:{ride_id}`: a Ride API usa `haversine(pickup, dest)` e `updated_at` da corrida em `IN_PROGRESS` até agora × `TIME_WARP`. | http-api |
| C18 | Códigos de rejeição do Ingest: `invalid_entity_id`, `kind_mismatch`, `outside_area`, `invalid_seq`, `invalid_speed`, `invalid_heading`, `invalid_phase`, `ride_id_without_phase`. Lote ou corpo grandes demais: `413 batch_too_large` / `413 body_too_large`. | http-api, events |
| C19 | Erros HTTP genéricos: `401 unauthorized`, `403 forbidden`, `400 invalid_query`, `503 dependency_unavailable`; `complete` ganha `409 no_position`. | http-api |
| C20 | **Gateway vira StatefulSet** (`gateway-0`, `gateway-1`), para que o consumer group `gateway-<POD_NAME>` seja reaproveitado no restart. `POD_NAME` (Downward API) é injetado em todos os pods. `GATEWAY_ALLOWED_ORIGINS` (default `*` com `DEV_MODE`). | config, kafka, http-api |
| C21 | Mensagem `positions` usa `id` = `entity_id` completo e ganha `removed: [entity_id]` para entidades sem posição há mais de 30 s. | http-api |
| C22 | Sharding do simulador: carro pertence ao pod se `driver_id % SIM_REPLICAS == ordinal`; passageiro se `passenger_id % SIM_REPLICAS == ordinal`. | config |
| C23 | `sim_ts_ms = SIM_EPOCH_MS + (agora_ms − SIM_EPOCH_MS) × TIME_WARP`, com `SIM_EPOCH_MS = 1767225600000` (2026-01-01 UTC). Nunca volta no restart e é igual entre pods. | config, events |
| C24 | `/v1/sim/stats`: `last_tick_ms` é um instante Unix em ms; cada chamada responde por um pod; o painel agrega. `TIME_WARP` é só env (o painel mostra, não altera). | http-api |
| C25 | Números de infraestrutura: service headless `simulator-headless`; KEDA do processor com `lagThreshold 1000`, máx. 12; KEDA do worker com alvo de backlog 20, máx. 6; port-forward do Postgres 15432; leitura do Kafka a partir do host via `kubectl exec … rpk`. `migrate` é um Job com `PG_DSN`. OSRM fica no namespace `rm`. | config |
| C26 | Donos de pendências sem dono: `metrics-server` → I08; `make chaos-*` → Q01; Dockerfile e `/healthz` do painel → W01; `.dockerignore` → F01. B03 e B12 podem alterar **uma linha marcada** no `main.go` do serviço (B02 e B11 deixam o marcador). | TODO |

## Rodada 3 (ao alinhar as tarefas)

| # | Decisão | Contratos |
|---|---|---|
| C27 | Demonstração da pausa: como a pausa é global, A e B congelam no mesmo ponto; ao fim, exatamente uma vence pelo Postgres (qualquer uma) e o fence incrementa uma vez. Testes verificam o invariante, não o vencedor. | temporal |
| C28 | `set-mode` com valor inválido é recusado com `invalid_mode` (a Ride API valida antes e responde 400). | temporal |
| C29 | `OfferView` ganha `seq`. | http-api |
| C30 | `RoundBackoff` não é aplicado depois da última rodada; `MarkNoDriver` vem em seguida. | temporal |
| C31 | `ride:{id}:mode` é escrito pela activity `SetMode` (worker); exemplos JSON omitem campos ausentes em vez de `null`. | valkey, http-api |
