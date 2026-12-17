# daas-core

Единственный публичный HTTP API DaaS и единственный публикатор outbox. Код на Go 1.23 (в `go.mod` зафиксирован 1.23.12).

На этапе S0 процесс отвечает на `GET /healthz`. Остальные сценарии (тенанты, паспорт, граф, поиск, CI, SSE, операции) подключаются следующими задачами. Контракт HTTP и схема базы уже закреплены файлами сверки.

## Слои

Зависимости идут только вниз:

```text
handler (HTTP, очередь, CLI)
  -> service / use case
    -> repository или внешний клиент
```

Доменная модель не импортирует транспорт и драйвер хранилища.

- Handler разбирает вход, вызывает один use case и переводит доменную ошибку в ответ.
- Use case не знает про JSON-теги HTTP и про SQL.
- Repository не содержит правил сценария.
- DTO транспорта лежат рядом с handler, не в пакете модели.

Handler не импортирует `pgx`. Repo не импортирует `net/http`. У модели домена нет json-тегов.

## Пакеты

Дерево из спеки `docs/specs/daas-core/packages.md` тега `spec-v1.0`:

```text
daas-core/
  cmd/core/main.go
  internal/platform/config/config.go
  internal/platform/log/log.go
  internal/platform/httpx/router.go
  internal/platform/httpx/error.go
  internal/platform/postgres/db.go
  internal/platform/rabbit/client.go
  internal/platform/qdrant/search.go
  internal/platform/crypto/token.go
  internal/platform/outbox/dispatcher.go
  internal/identity/model.go
  internal/identity/service.go
  internal/identity/repo.go
  internal/identity/handler.go
  internal/catalog/model.go
  internal/catalog/service.go
  internal/catalog/repo.go
  internal/catalog/handler.go
  internal/docs/model.go
  internal/docs/service.go
  internal/docs/repo.go
  internal/docs/handler.go
  internal/graph/model.go
  internal/graph/service.go
  internal/graph/repo.go
  internal/graph/handler.go
  internal/resolver/service.go
  internal/resolver/repo.go
  internal/resolver/worker.go
  internal/search/service.go
  internal/search/handler.go
  internal/ci/service.go
  internal/ci/handler.go
  internal/ci/batcher.go
  internal/ops/service.go
  internal/ops/handler.go
  internal/ops/dlq_worker.go
  internal/ops/reaper.go
  internal/sse/handler.go
  migrations/000001_init.up.sql
  migrations/000001_init.down.sql
  contracts/routes.txt
  .golangci.yml
  Dockerfile
  README.md
```

Сейчас в репозитории есть `cmd/core` (`GET /healthz`), миграция `migrations/000001_init.up.sql`, список маршрутов `contracts/routes.txt`, линтер, Dockerfile и CI. Каталогов `internal` и файла `migrations/000001_init.down.sql` в S0 нет: их добавляют следующие задачи. Порог покрытия 80% statements считается по пакетам `internal`, кроме `internal/platform`. Пока таких пакетов нет, порог не нарушен.

## Переменные окружения

Сейчас процесс читает только `DAAS_CORE_HTTP_ADDR`. Если переменная пустая, адрес `:8080`. Остальные переменные из спеки этот каркас не читает.

## Локальный запуск

```bash
go run ./cmd/core
```

Проверка:

```bash
curl -sS http://127.0.0.1:8080/healthz
```

Ответ: `{"status":"ok"}`.

## Локальные проверки

Нужны Go 1.23.12, golangci-lint v1.64.8, python3, git и diff.

Линтер (набор `errcheck`, `govet`, `staticcheck`, `revive`, `ineffassign`, `unused`, `gofmt`, `goimports`, таймаут 5m):

```bash
golangci-lint run --timeout 5m
```

Unit-тесты и порог 80% statements:

```bash
bash scripts/check-unit.sh
```

Сверка `migrations/000001_init.up.sql` и `contracts/routes.txt` с тегом из `spec.lock`:

```bash
bash scripts/check-contracts.sh
```

Скрипт сам клонирует `https://github.com/t1menar/daas-infra.git` на тег из `spec.lock`, если рядом нет каталога `spec/`. В CI каталог `spec/` готовит checkout. Миграция сравнивается с `docs/data/postgres-ddl.sql` после удаления строк `BEGIN;` и `COMMIT;`. `contracts/routes.txt` сравнивается со списком `METHOD /path` из `docs/contracts/openapi/daas-core.yaml`.

## Сборка Docker

Образ multi-stage. Сборка с `CGO_ENABLED=0` под `linux/amd64` и `linux/arm64`. Runtime: `alpine:3.20`, пользователь `daas` с uid 10001, `HEALTHCHECK` на `/healthz`. Образ в реестр не пушится.

```bash
docker buildx build --platform linux/amd64,linux/arm64 --output type=cacheonly .
```

Одна архитектура для локального запуска:

```bash
docker build -t daas-core .
docker run --rm -p 8080:8080 daas-core
```

## Спека

`spec.lock` закрепляет репозиторий и тег `spec-v1.0`. Этот тег указывает на коммит `95d3278ab1b2dfa1509241699e6b233b986696ac`.
