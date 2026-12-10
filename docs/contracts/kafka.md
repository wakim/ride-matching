# Contrato: Kafka

Broker: Redpanda (API Kafka). Cliente Go: `franz-go`. Encoding: JSON UTF-8 (sem schema registry).

## Tópicos

| Tópico | Partições | Chave | Retenção | Produtor | Consumidores |
|---|---|---|---|---|---|
| `locations` | 12 | `entity_id` (`driver:42`, `passenger:7`) | 1 h | ingest | processor (group `processor`), gateway (group `gateway-<POD_NAME>`) |
| `ride-events` | 12 | `ride_id` (UUID texto) | 7 dias | relay | gateway (group `gateway-<POD_NAME>`), simulator (sem group, ver abaixo) |
| `ride-events.dlq` | 1 | `ride_id` | 7 dias | qualquer consumidor de `ride-events` | inspeção manual |

Criação: Job/hook do Helm com `rpk topic create` (tarefa I02). Nenhum serviço cria tópico automaticamente (`auto_create_topics_enabled=false`).

## Headers

| Header | Em | Valor |
|---|---|---|
| `event_id` | ride-events | UUID do evento (igual ao do envelope) |
| `type` | ride-events | tipo do evento (`DriverOffered`, …) |
| `traceparent` | ambos | contexto W3C, quando houver |

## Produção

- Producer com `acks=all`, idempotente (padrão do franz-go), `linger` ≤ 5 ms.
- O Ingest usa produce **síncrono** por lote: só responde 2xx depois que todos os registros do lote tiverem ack.
- O Relay publica e só marca `published_at` depois do ack.

## Consumo

| Consumidor | Modo | Início | Commit |
|---|---|---|---|
| processor | group `processor`, cooperative-sticky | `latest` na primeira vez | após processar cada lote (at-least-once) |
| gateway (StatefulSet) | group `gateway-<POD_NAME>` (um por pod estável, lê todas as partições) | `latest` | autocommit (perder posições é aceitável) |
| simulator | sem group; `ConsumePartitions` em todas as 12 partições de `ride-events` | fim do tópico no start | sem commit (estado vem do snapshot no restart) |

Regras:

- Todo consumidor de `ride-events` deduplica por `event_id` (LRU em memória de 10 000 ids basta) e ignora eventos com `version` ≤ última vista para aquele `ride_id`.
- Mensagem que não decodifica: consumidores de `ride-events` enviam para `ride-events.dlq` com header `error`; o processor apenas loga e incrementa `rm_processor_bad_messages_total` (sem DLQ para `locations`).
- KEDA: `maxReplicaCount` de qualquer consumidor em group compartilhado = 12.
