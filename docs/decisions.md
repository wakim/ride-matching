# Decisões de arquitetura

Formato curto: decisão, motivo, consequência. Mudar uma decisão exige atualizar este arquivo e os contratos afetados no mesmo PR.

### ADR-01 Comandos vão direto ao Temporal; fatos vão pelo Kafka
- **Motivo:** comandos precisam de resposta síncrona e validação contra o estado atual (Temporal Update com validator). Fatos têm volume alto ou vários consumidores.
- **Consequência:** só existem dois tópicos de domínio: `locations` e `ride-events`. Não existe tópico de pedidos.

### ADR-02 O Postgres é o árbitro do double-match; o lock no Valkey é otimização
- **Motivo:** `INCR` no Valkey não é fonte segura de fencing token (replicação assíncrona, restart zera). O token nasce no `UPDATE … fence = fence + 1 RETURNING fence`.
- **Consequência:** toda escrita no motorista depois da reserva usa `WHERE fence = $t AND offer_ride = $r`. Se o Valkey cair, o sistema fica mais lento, nunca incorreto.

### ADR-03 Um `RideWorkflow` por corrida, do pedido ao pagamento
- **Motivo:** timers duráveis, retries e máquina de estados sem código de infraestrutura.
- **Consequência:** o workflow só decide; todo I/O fica em activities idempotentes. `WorkflowID = ride-{ride_id}` com `REJECT_DUPLICATE`.

### ADR-04 Outbox transacional + Relay com advisory lock
- **Motivo:** evitar escrita dupla (Postgres e Kafka). Advisory lock numa sessão dedicada dá um líder único sem depender do Valkey.
- **Consequência:** publicação at-least-once; consumidores deduplicam por `event_id`. O Relay lê `published_at IS NULL`, nunca por watermark de id.

### ADR-05 Posições carregam `ride_id`, `phase`, `seq` e `sim_ts_ms`
- **Motivo:** não existe ordem entre `locations` e `ride-events`. Com a corrida e a fase carimbadas na própria posição, o Processor não depende do outro tópico.
- **Consequência:** o simulador precisa saber a fase de cada carro (segue `ride-events`). O Processor busca o alvo da corrida no Postgres no primeiro uso e guarda em `trip:{ride_id}`.

### ADR-06 Location Processor único (GEO + geofence)
- **Motivo:** mesmo tópico, mesmo armazenamento, mesma métrica de escala.
- **Consequência:** um serviço, um consumer group. Lógica de corrida lenta atrasaria o GEO; aceitável no volume do projeto.

### ADR-07 Gateway com consumer group por pod, sem pub/sub
- **Motivo:** com 2 pods e um operador, cada pod ler tudo é barato e elimina um salto.
- **Consequência:** não escala para dezenas de pods; documentado como limite conhecido.

### ADR-08 Sem app de motorista; o painel age em nome do motorista com token de dev
- **Motivo:** foco no backend. A API é a mesma que um app real usaria.
- **Consequência:** `DEV_MODE=true` habilita `POST /v1/dev/token`. A Ride API sempre confere `token.driver_id` contra a oferta.

### ADR-09 Simulador no cluster, rotas reais do OSRM, sharding por `driver_id % N`
- **Motivo:** carga e movimento realistas; o simulador escala como qualquer serviço.
- **Consequência:** mudar réplicas com a simulação pausada. Recuperação pós-restart por `GEOPOS drivers:all` e `GET /v1/rides?status=active`.

### ADR-10 Testes de integração com testcontainers; cluster só para E2E
- **Motivo:** permitir que tarefas de backend avancem em paralelo, sem esperar a infraestrutura do cluster.
- **Consequência:** cada serviço tem testes que sobem Redpanda, Valkey e Postgres em containers; o Temporal usa `testsuite` (unidade) ou o dev server (integração).
