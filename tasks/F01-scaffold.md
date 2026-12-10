---
id: F01
title: Scaffold do repositório, Makefile, lint, Dockerfile, platform básico
track: fundação
status: todo
assignee: ""
depends_on: []
contracts: [config.md]
---

## Contexto

Primeira tarefa do projeto. Nada compila ainda: não existe `go.mod`, nem `Makefile`, nem os pacotes de infraestrutura compartilhada que todos os binários (`cmd/*`) vão usar. Todas as outras tarefas dependem, direta ou indiretamente, desta. O que for decidido aqui (assinaturas de `config`, `logx`, `otelx`, `httpx`) vira API usada por mais de dez tarefas em paralelo, então **as assinaturas abaixo são obrigatórias**; pode acrescentar funções, não renomear nem mudar as listadas.

Leia antes: `README.md`, `docs/conventions.md` (layout, Go, observabilidade, Makefile) e `docs/contracts/config.md` (variáveis de ambiente comuns e portas).

## Objetivo

Repositório Go `ridematching` compilando, com `make lint` e `make test` passando, um `Dockerfile` multi-stage que gera a imagem de qualquer serviço via `ARG SERVICE`, e os pacotes `internal/platform/{config,logx,otelx,httpx}` prontos e testados.

## Escopo

**Dentro**

- `go.mod` (`module ridematching`, `go 1.23`) e `go.sum`.
- `Makefile` com `lint`, `test`, `test-int`, e stubs de `up`, `down`, `e2e`.
- `.golangci.yml` (golangci-lint v2).
- `Dockerfile` multi-stage (distroless static).
- `.gitignore` e `.dockerignore` (dono: F01, ver `CHANGES.md` C26).
- Pacotes `internal/platform/config`, `logx`, `otelx`, `httpx` com testes de unidade.

**Fora**

- Tipos de contrato e clientes de Kafka/Valkey/Postgres/Temporal (F02).
- Cluster kind, Tiltfile e implementação real de `make up/down` (I01). `make e2e` real (Q01).
- Qualquer `cmd/<servico>/main.go`.

## Arquivos

Pode criar/alterar:

- `go.mod`, `go.sum`
- `Makefile`
- `.golangci.yml`
- `Dockerfile`
- `.gitignore`
- `.dockerignore`
- `internal/platform/config/**`
- `internal/platform/logx/**`
- `internal/platform/otelx/**`
- `internal/platform/httpx/**`

## Especificação

### 1. `go.mod`

```
module ridematching

go 1.23
```

Dependências diretas que esta tarefa traz (as demais entram na F02):

- `github.com/prometheus/client_golang`
- `go.opentelemetry.io/otel`, `go.opentelemetry.io/otel/sdk`, `go.opentelemetry.io/otel/sdk/metric`
- `go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc`
- `go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc`
- `go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp`
- `github.com/stretchr/testify`

**Mantenha `go 1.23`.** Se `go get` tentar subir a diretiva `go` (algumas versões recentes de bibliotecas exigem 1.24+), fixe uma versão anterior da biblioteca compatível com 1.23. Não adicione linha `toolchain` acima de 1.23.x.

### 2. `Makefile`

```make
SHELL := bash
GO    ?= go
RACE  ?= -race          # em Windows sem gcc: make test RACE=
PKGS  ?= ./...

.PHONY: lint test test-int build tidy fmt docker up down e2e

lint:
	golangci-lint run $(PKGS)

test:
	$(GO) test $(RACE) -count=1 $(PKGS)

test-int:
	$(GO) test $(RACE) -count=1 -tags=integration -timeout=15m $(PKGS)

build:
	$(GO) build $(PKGS)

tidy:
	$(GO) mod tidy

fmt:
	golangci-lint fmt

# Gera ridematching/<SERVICE>:dev. Uso: make docker SERVICE=ingest
docker:
	@test -n "$(SERVICE)" || (echo "SERVICE é obrigatório" && exit 1)
	docker build --build-arg SERVICE=$(SERVICE) -t ridematching/$(SERVICE):dev .

# --- Alvos de cluster: implementados pela I01 (up/down) e Q01 (e2e) ---
up:
	@echo "make up: ainda não implementado (tarefa I01)" && exit 1

down:
	@echo "make down: ainda não implementado (tarefa I01)" && exit 1

e2e:
	@echo "make e2e: ainda não implementado (tarefa Q01)" && exit 1
```

Os stubs devem existir com estes nomes exatos para que I01 e Q01 apenas substituam o corpo.

### 3. `.golangci.yml` (golangci-lint v2)

```yaml
version: "2"
run:
  timeout: 5m
  build-tags: [integration, e2e]
linters:
  default: standard        # errcheck, govet, ineffassign, staticcheck, unused
  enable:
    - bodyclose
    - errorlint
    - misspell
    - noctx
    - unconvert
    - revive
    - gocritic
  settings:
    revive:
      rules:
        - name: exported
          disabled: true
    misspell:
      locale: US
  exclusions:
    rules:
      - path: _test\.go
        linters: [noctx, bodyclose]
formatters:
  enable: [gofmt, goimports]
  settings:
    goimports:
      local-prefixes: [ridematching]
```

`misspell` com locale US não deve acusar comentários em português; se acusar, desligue `misspell` e anote.

### 4. `Dockerfile`

```dockerfile
# syntax=docker/dockerfile:1.7
FROM golang:1.23-bookworm AS build
ARG SERVICE
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN test -n "$SERVICE" || (echo "build-arg SERVICE obrigatório" && false)
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/app ./cmd/${SERVICE}

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app /app
USER nonroot:nonroot
ENTRYPOINT ["/app"]
```

A mesma imagem base serve para todos os serviços Go, inclusive `migrate`. Tag convencionada: `ridematching/<service>:dev`.

### 5. `.gitignore` e `.dockerignore`

`.gitignore`, mínimo: `/bin/`, `/dist/`, `*.out`, `coverage*`, `.env`, `.env.*`, `tilt_modules/`, `.tilt-dev/`, `node_modules/`, `web/panel/.output/`, `web/panel/.vinxi/`, `.idea/`, `.vscode/`, `*.osm.pbf`, `*.osrm*`.

`.dockerignore` (F01 é dona, `CHANGES.md` C26), mínimo: `.git`, `web/`, `loadtest/`, `tests/e2e/`, `**/node_modules`, `*.osm.pbf`, `*.osrm*`, `tilt_modules/`, `.tilt-dev/`. O painel tem Dockerfile próprio (W01) com contexto em `web/panel`, então excluir `web/` daqui não o afeta.

### 6. `internal/platform/config`

Lê as variáveis comuns de `config.md` e oferece um leitor para as específicas. Sem estado global; leitura injetável para teste.

```go
package config

type Common struct {
    ServiceName       string   // SERVICE_NAME, default = defaultService passado a Load
    HTTPAddr          string   // HTTP_ADDR, default ":8080"
    AdminAddr         string   // ADMIN_ADDR, default ":9090"
    LogLevel          string   // LOG_LEVEL, default "info" (debug|info|warn|error)
    KafkaBrokers      []string // KAFKA_BROKERS, default "redpanda.rm-infra.svc:9092", separado por vírgula, itens com TrimSpace, vazios descartados
    ValkeyAddr        string   // VALKEY_ADDR, default "valkey.rm-infra.svc:6379"
    PGDSN             string   // PG_DSN, default "postgres://rm:rm@postgres.rm-infra.svc:5432/rm?sslmode=disable"
    TemporalAddr      string   // TEMPORAL_ADDR, default "temporal-frontend.rm-infra.svc:7233"
    TemporalNamespace string   // TEMPORAL_NAMESPACE, default "default"
    OTLPEndpoint      string   // OTEL_EXPORTER_OTLP_ENDPOINT, default "http://otel-collector.rm-obs.svc:4317"; vazio desliga traces
    DevMode           bool     // DEV_MODE, default false
    DevJWTSecret      string   // DEV_JWT_SECRET, obrigatório se DevMode
    TimeWarp          int      // TIME_WARP, default 1, inteiro >= 1
    SimEpochMS        int64    // SIM_EPOCH_MS, default 1767225600000 (2026-01-01 UTC), ver CHANGES.md C23
    PodName           string   // POD_NAME (Downward API em todos os pods, C20), default os.Hostname()
}

// LookupFunc tem a assinatura de os.LookupEnv.
type LookupFunc func(key string) (string, bool)

// Load lê as variáveis comuns do ambiente do processo.
func Load(defaultService string) (Common, error)
// LoadFrom é Load com fonte injetável (testes).
func LoadFrom(defaultService string, lookup LookupFunc) (Common, error)

// Reader lê variáveis específicas acumulando erros de parse.
type Reader struct { /* lookup + []error */ }
func NewReader() *Reader                       // usa os.LookupEnv
func NewReaderFrom(lookup LookupFunc) *Reader
func (r *Reader) String(key, def string) string
func (r *Reader) Int(key string, def int) int
func (r *Reader) Int64(key string, def int64) int64
func (r *Reader) Float64(key string, def float64) float64
func (r *Reader) Bool(key string, def bool) bool
func (r *Reader) Float64List(key string, def []float64) []float64 // "1000,2000,3000"
func (r *Reader) StringList(key string, def []string) []string
func (r *Reader) DurationMS(key string, def time.Duration) time.Duration // valor em ms inteiros
func (r *Reader) DurationS(key string, def time.Duration) time.Duration  // valor em s inteiros
func (r *Reader) Required(key string) string   // erro acumulado se ausente/vazio
func (r *Reader) Err() error                    // errors.Join de todos os erros; nil se nenhum
```

Regras:

- Variável **definida mas vazia** usa o default, **exceto** `OTEL_EXPORTER_OTLP_ENDPOINT`: definida e vazia significa "desligado" (`OTLPEndpoint == ""`). Use `lookup` (não `os.Getenv`) para distinguir.
- `Load` falha (erro com o nome da variável) se: `TIME_WARP` não for inteiro ≥ 1; `SIM_EPOCH_MS` não for inteiro ≥ 0; `LOG_LEVEL` fora de `debug|info|warn|error`; `DEV_MODE` não parseável por `strconv.ParseBool`; `DEV_MODE=true` sem `DEV_JWT_SECRET`.
- Mensagens de erro: `config: TIME_WARP: must be integer >= 1, got "0"`.
- Exemplo de uso num `main` (documente em `doc.go`):

```go
cfg, err := config.Load("ingest")
r := config.NewReader()
maxBatch := r.Int("INGEST_MAX_BATCH", 5000)
if err := errors.Join(err, r.Err()); err != nil { log.Fatal(err) }
```

### 7. `internal/platform/logx`

```go
package logx

const (
    KeyService  = "service"
    KeyTraceID  = "trace_id"
    KeySpanID   = "span_id"
    KeyRideID   = "ride_id"
    KeyDriverID = "driver_id"
)

// New cria logger JSON em w com atributo fixo service=<service> e nível level.
// Nível inválido cai para info. Os registros feitos com *Context(ctx, ...) ganham
// trace_id e span_id do span OTel ativo em ctx, se houver (span válido).
func New(service, level string, w io.Writer) *slog.Logger
func ParseLevel(s string) (slog.Level, error)
// WithRide/WithDriver retornam logger com o atributo correspondente.
func WithRide(l *slog.Logger, rideID string) *slog.Logger
func WithDriver(l *slog.Logger, driverID int) *slog.Logger
```

Implementação: um `slog.Handler` que embrulha `slog.NewJSONHandler` e, em `Handle(ctx, rec)`, lê `trace.SpanContextFromContext(ctx)`; se `IsValid()`, adiciona `trace_id` (hex) e `span_id`. `WithAttrs`/`WithGroup` devem preservar o embrulho. Campo de tempo `time` em RFC 3339 (padrão do slog), `msg`, `level`.

### 8. `internal/platform/otelx`

```go
package otelx

type Options struct {
    ServiceName string // resource service.name
    Version     string // resource service.version (opcional, default "dev")
    Endpoint    string // OTEL_EXPORTER_OTLP_ENDPOINT; "" = noop
    PodName     string // resource k8s.pod.name (opcional)
}

// Setup configura globais: TracerProvider, MeterProvider e TextMapPropagator
// (TraceContext + Baggage). Com Endpoint vazio, instala providers noop, mas
// SEMPRE instala o propagator (para repassar traceparent mesmo sem exportar).
// Retorna shutdown que faz flush; seguro chamar com Endpoint vazio.
func Setup(ctx context.Context, opts Options) (shutdown func(context.Context) error, err error)

func Tracer(name string) trace.Tracer   // atalho para otel.Tracer
func Meter(name string) metric.Meter    // atalho para otel.Meter
```

Detalhes:

- Exporters OTLP **gRPC**: `otlptracegrpc.New(ctx, otlptracegrpc.WithEndpointURL(opts.Endpoint))` e `otlpmetricgrpc.New(ctx, otlpmetricgrpc.WithEndpointURL(opts.Endpoint))`. Esquema `http://` implica conexão sem TLS.
- Traces com `sdktrace.NewBatchSpanProcessor`, sampler `ParentBased(AlwaysSample)`.
- Métricas OTel com `sdkmetric.NewPeriodicReader` (intervalo 15 s). As métricas "oficiais" do projeto (prefixo `rm_`) são Prometheus via `httpx`; o MeterProvider existe para instrumentações de bibliotecas (ex.: Temporal SDK).
- `Setup` não pode bloquear se o Collector não existir: o exporter gRPC conecta de forma preguiçosa. Não use `WithBlock`.
- Resource: `semconv` `service.name`, `service.version`, `k8s.pod.name` se houver.

### 9. `internal/platform/httpx`

Servidor admin, middleware e helpers JSON usados por todos os serviços.

```go
package httpx

// Check é uma verificação de prontidão (Postgres, Kafka, Valkey, Temporal...).
type Check struct {
    Name string
    Fn   func(ctx context.Context) error
}

type Admin struct {
    Registry   *prometheus.Registry   // servido em /metrics
    Registerer prometheus.Registerer  // = Registry embrulhado com label constante service=<service>
    Mux        *http.ServeMux         // para rotas extras (ex.: worker /debug/pause)
    // privados: addr, checks, server
}

// NewAdmin cria o admin em addr com /healthz, /readyz e /metrics. O Registry
// já inclui collectors.NewGoCollector() e collectors.NewProcessCollector(...).
func NewAdmin(service, addr string, checks ...Check) *Admin
func (a *Admin) AddCheck(c Check)
func (a *Admin) Server() *http.Server

// Run sobe todos os servidores e bloqueia até ctx ser cancelado ou um servidor
// falhar. No cancelamento, chama Shutdown em todos com timeout de 20 s.
// Retorna nil em encerramento limpo (http.ErrServerClosed não é erro).
func Run(ctx context.Context, servers ...*http.Server) error

// SignalContext = signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM).
func SignalContext(parent context.Context) (context.Context, context.CancelFunc)

// Middleware para a API pública: span OTel (otelhttp, propagação W3C),
// métricas rm_http_* e recuperação de panic (500 + log).
func Middleware(service string, reg prometheus.Registerer, next http.Handler) http.Handler

// Helpers de resposta. Corpo de erro sempre {"error": code, "message": msg} (http-api.md).
func WriteJSON(w http.ResponseWriter, status int, v any)
func WriteError(w http.ResponseWriter, status int, code, message string)
func DecodeJSON(r *http.Request, v any, maxBytes int64) error // DisallowUnknownFields NÃO; body vazio = erro
```

Comportamento:

- `GET /healthz` → `200 {"status":"ok"}` sempre que o processo estiver de pé.
- `GET /readyz` → roda todos os checks em paralelo com timeout de 2 s cada; todos OK → `200 {"status":"ok"}`; algum falha → `503 {"status":"unavailable","failed":{"<name>":"<erro>"}}`.
- `GET /metrics` → `promhttp.HandlerFor(a.Registry, promhttp.HandlerOpts{})`.
- `Middleware` usa como `route` o padrão do `http.ServeMux` (Go 1.22+: `r.Pattern`) para evitar cardinalidade alta; sem padrão, `"unmatched"`.

Exemplo de `main` (documente em `doc.go` do `httpx`):

```go
ctx, stop := httpx.SignalContext(context.Background())
defer stop()
admin := httpx.NewAdmin(cfg.ServiceName, cfg.AdminAddr, httpx.Check{Name: "kafka", Fn: pingKafka})
api := &http.Server{Addr: cfg.HTTPAddr, Handler: httpx.Middleware(cfg.ServiceName, admin.Registerer, mux)}
if err := httpx.Run(ctx, admin.Server(), api); err != nil { logger.Error("run", "err", err) }
```

## Métricas e logs

Emitidas pelo `httpx.Middleware` (todas com label `service`, aplicada pelo `Registerer`):

| Métrica | Tipo | Labels |
|---|---|---|
| `rm_http_requests_total` | counter | `route`, `method`, `code` |
| `rm_http_request_duration_seconds` | histogram (buckets padrão do Prometheus) | `route`, `method` |
| `rm_http_inflight_requests` | gauge | — |

Logs: JSON em stdout com `time`, `level`, `msg`, `service`, e `trace_id`/`span_id` quando houver span. Panic recuperado no middleware loga em `error` com `route` e `panic`.

## Critérios de aceite

- [ ] `go build ./...` passa com `go 1.23` no `go.mod` (sem diretiva `go` maior).
- [ ] `make lint` passa (golangci-lint v2).
- [ ] `make test` passa; cada pacote de `internal/platform/{config,logx,otelx,httpx}` tem testes.
- [ ] `config`: testes de tabela cobrindo defaults, override, `KAFKA_BROKERS` com espaços e vírgula final, `OTEL_EXPORTER_OTLP_ENDPOINT=""` desliga, `TIME_WARP=0` falha, `SIM_EPOCH_MS` com default `1767225600000`, `POD_NAME` lido do ambiente (e `os.Hostname()` sem ele), `DEV_MODE=true` sem segredo falha, `Reader` acumulando dois erros.
- [ ] `logx`: teste que escreve num `bytes.Buffer`, decodifica o JSON e confere `service`, e confere `trace_id` presente quando o ctx tem span válido (use `sdktrace.NewTracerProvider()` em memória) e ausente sem span.
- [ ] `otelx`: `Setup` com `Endpoint: ""` retorna sem erro e `shutdown` funciona; `otel.GetTextMapPropagator()` injeta `traceparent` num carrier após `Setup`; `Setup` com endpoint inalcançável (`http://127.0.0.1:1`) retorna em < 1 s.
- [ ] `httpx`: testes com `httptest` para `/healthz` 200, `/readyz` 200 com check OK e 503 com check falhando (JSON com `failed`), `/metrics` contém `go_goroutines`; `Middleware` incrementa `rm_http_requests_total` com `route` do padrão; `WriteError` gera `{"error","message"}`.
- [ ] `Run`: teste que cancela o ctx e verifica retorno `nil` em < 2 s.
- [ ] `docker build --build-arg SERVICE=<x> .` funciona (verificar com um `cmd/hello/main.go` temporário **não commitado**, ver "Como testar").
- [ ] `.dockerignore` existe e exclui ao menos `.git`, `web/`, `**/node_modules`, `*.osm.pbf` e `*.osrm*`.
- [ ] `make up`, `make down`, `make e2e` existem e saem com código ≠ 0 e mensagem apontando I01/Q01.

## Como testar

```bash
go build ./...
make lint
make test            # em Windows sem gcc: make test RACE=
go test ./internal/platform/... -run . -v

# Dockerfile (não commitar cmd/hello)
mkdir -p cmd/hello && printf 'package main\nfunc main(){println("ok")}\n' > cmd/hello/main.go
docker build --build-arg SERVICE=hello -t ridematching/hello:dev .
docker run --rm ridematching/hello:dev     # imprime ok
rm -rf cmd/hello
```

## Armadilhas

- **Diretiva `go` subindo sozinha.** `go get` de versões novas do OTel/testify pode reescrever `go 1.23` para `go 1.24`. Confira o `go.mod` depois de cada `go get` e fixe versões compatíveis.
- **`-race` no Windows** exige cgo/gcc; por isso `RACE ?= -race` é sobrescrevível.
- **`OTEL_EXPORTER_OTLP_ENDPOINT` vazio** precisa desligar traces; `os.Getenv` não distingue vazio de ausente: use `LookupFunc`.
- **`WithEndpointURL` vs `WithEndpoint`.** `WithEndpoint` espera `host:port` sem esquema; o contrato usa URL com `http://`. Use `WithEndpointURL`.
- **Registry global.** Não use `prometheus.DefaultRegisterer`; cada `Admin` tem o seu. Testes criam vários `Admin` no mesmo processo e o global causaria `duplicate metrics collector registration`.
- **`r.Pattern`** só é preenchido quando o handler é chamado via `http.ServeMux`; o middleware deve ler o padrão **depois** de `next.ServeHTTP` (ou embrulhar cada rota). Teste isso.
- **Contexto de build Docker grande**: sem `.dockerignore`, `web/panel/node_modules` e arquivos `.osrm` entram no contexto. Por isso o `.dockerignore` faz parte desta tarefa (seção 5).
- Distroless `nonroot` não tem shell: nada de `HEALTHCHECK` com `curl`; os probes ficam no Kubernetes.

## Notas do implementador

