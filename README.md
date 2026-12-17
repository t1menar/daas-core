# daas-core

Единственный публичный HTTP API DaaS и единственный публикатор outbox. Код на Go 1.23 (в `go.mod` зафиксирован 1.23.12).

Сейчас процесс читает конфигурацию из переменных окружения, пишет структурный JSON-лог, при старте применяет миграции PostgreSQL и отвечает на `GET /healthz` и `GET /readyz`. API тенантов создаёт, показывает список, читает, правит имя и deploy-токен и удаляет тенанта вместе с сервисами. API сервисов создаёт сервис с job `init`, показывает список страницами по 100, читает паспорт, правит ручные поля и удаляет сервис. API разделов отдаёт оглавление сервиса, тело текущего раздела и историю версий. `GET /internal/tenants/{tenantId}/git-credential` расшифровывает токен для analyzer. `GET /api/v1/graph` собирает узлы и по одной линии на пару. Админка читает job и выполняет retry, reanalyze, diagnose и cancel. Процесс поднимает единственный диспетчер outbox, приёмник `q.dlq` и резолвер `q.resolve`. Reaper подключается следующей задачей.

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

Дерево из спеки `docs/specs/daas-core/packages.md` тега `spec-v1.1`:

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
  internal/identity/
  internal/catalog/
  internal/docs/
  internal/graph/
  internal/resolver/
  internal/search/
  internal/ci/
  internal/ops/
  internal/sse/
  migrations/000001_init.up.sql
  migrations/000001_init.down.sql
  contracts/routes.txt
  .golangci.yml
  Dockerfile
  README.md
```

`internal/platform` содержит конфиг, лог, HTTP, клиенты Postgres, RabbitMQ и Qdrant и шифрование deploy-токена (`internal/platform/crypto`). HTTP-слой ставит `X-Trace-Id`, конверт ошибок и проверку тела и query по схемам OpenAPI. `internal/platform/postgres` проверяет доступность (`SELECT 1`) и применяет миграции. Пакеты сценариев (`identity`, `catalog`, `docs`, `graph`, `resolver`, `search`, `ci`, `ops`, `sse`) задают слои handler, service и repo. `internal/identity` ведёт тенанта: список, создание, чтение, правка, удаление и git-credential. `internal/catalog` создаёт сервис, ставит job `init` и строки outbox, отдаёт страницу списка, собирает паспорт, правит ручные поля и удаляет сервис. `internal/docs` читает оглавление, текущее тело раздела и версии от новых к старым. `internal/graph` собирает узлы живых сервисов, заглушки, базы и брокеры, склеивает активные интеграции в одну линию на пару и обходит соседей для impact. `internal/resolver` потребляет `job.resolve` и связывает цели по алиасу, отпечатку и топику. `internal/platform/outbox` - единственный публикатор брокера. `internal/ops` принимает `q.dlq` и обслуживает операции job в админке. Поиск, CI, SSE и reaper подключаются следующими задачами. Порог покрытия 80% statements считается по пакетам `internal`, кроме `internal/platform`.

`migrations/000001_init.down.sql` удаляет таблицы в порядке, обратном внешним ключам, затем функции и типы enum. Его вызывает инструмент миграций. На стенде с данными его не запускают.

## Переменные окружения

Конфигурационных файлов нет. Пустая строка значит, что переменная не задана. Если у переменной есть дефолт, он подставляется в коде. Чужие переменные процесс не читает.

Обязательные, без них процесс завершается с кодом 1 и одной JSON-строкой `CONFIG_INVALID`:

| Переменная | Смысл |
| --- | --- |
| `DAAS_DATABASE_URL` | DSN роли `daas_core` |
| `DAAS_MIGRATOR_DATABASE_URL` | DSN роли `daas_migrator` |
| `DAAS_RABBITMQ_URL` | AMQP URL |
| `DAAS_TOKEN_ENCRYPTION_KEY` | base64, ровно 32 байта |

`DAAS_TOKEN_ENCRYPTION_KEY_PREVIOUS` необязателен. Если он задан, это тоже base64 из 32 байт. Иначе старт падает с `CONFIG_INVALID`. Значения ключей и пароли в лог не пишутся. DSN в логе содержит схему, хост, имя базы и пользователя, без пароля.

`DAAS_CLOCK_NOW` читается только при `DAAS_PROFILE=test` и только как момент RFC3339. В других профилях переменная игнорируется.

Дефолты, если переменная не задана:

| Переменная | Дефолт |
| --- | --- |
| `DAAS_QDRANT_URL` | `http://qdrant:6333` |
| `DAAS_QDRANT_API_KEY` | пусто |
| `DAAS_QDRANT_ALIAS` | `docs_active` |
| `DAAS_CORE_HTTP_ADDR` | `:8080` |
| `DAAS_PUBLIC_BASE_URL` | `http://localhost:8080` |
| `DAAS_LOG_LEVEL` | `info` (`debug`, `info`, `warn`, `error`) |
| `DAAS_STALE_AFTER_DAYS` | `90` |
| `DAAS_UPDATE_BATCH_WINDOW_SEC` | `30` |
| `DAAS_UPDATE_BATCH_MAX_COMMITS` | `20` |
| `DAAS_UPDATE_BATCH_MAX_WAIT_SEC` | `120` |
| `DAAS_UPDATE_DIFF_MAX_BYTES` | `524288` |
| `DAAS_UPDATE_DIFF_MAX_FILES` | `80` |
| `DAAS_UPDATE_DIFF_MAX_UNCOMPRESSED_BYTES` | `5242880` |
| `DAAS_UPDATE_DIFF_MAX_COMPRESSED_BYTES` | `1048576` |
| `DAAS_SSE_RETENTION_HOURS` | `24` |
| `DAAS_SSE_CLEAN_INTERVAL_SEC` | `3600` |
| `DAAS_SSE_HEARTBEAT_SEC` | `15` |
| `DAAS_JOB_STALE_AFTER_SEC` | `90` |
| `DAAS_JOB_REAPER_INTERVAL_SEC` | `60` |
| `DAAS_JOB_MAX_ATTEMPTS` | `5` |
| `DAAS_RABBIT_PREFETCH_INDEX` | `4` |
| `DAAS_RABBIT_HEARTBEAT_SEC` | `30` |
| `DAAS_RRF_K` | `60` |
| `DAAS_RRF_DENSE_LIMIT` | `40` |
| `DAAS_RRF_SPARSE_LIMIT` | `40` |
| `DAAS_SEARCH_LIMIT` | `20` |
| `DAAS_IMPACT_DEPTH` | `3` |

Плейсхолдеры для локального запуска: `.env.example`.

## Миграции

Отдельного CLI нет. После чтения конфигурации и до прослушивания HTTP процесс применяет pending-миграции библиотекой golang-migrate v4. SQL вкомпилирован в бинарь из каталога `migrations`. Подключение берётся из `DAAS_MIGRATOR_DATABASE_URL`, это роль `daas_migrator`. Если в DSN нет `connect_timeout`, мигратор ставит 5 секунд.

Роли `daas_migrator`, `daas_core` и `daas_analyzer` должны уже существовать: их создаёт compose, не файл миграции. Паролей в SQL нет.

`migrations/000001_init.up.sql` побайтно совпадает с `docs/data/postgres-ddl.sql` закреплённой спеки после удаления строк `BEGIN;` и `COMMIT;`. Транзакцию на этот файл добавляет golang-migrate. `migrations/000001_init.down.sql` нужен инструменту, чтобы снять схему. На стенде с данными его не запускают.

Успех пишет одну JSON-строку с `msg` `migrate` и полем `version`. Повторный старт на уже применённой схеме версию не меняет. Ошибка миграции пишет `msg` `migrate` без пароля и без DSN, процесс завершается с кодом 1, HTTP не стартует.

## Локальный запуск

Нужны четыре обязательные переменные. Пример с плейсхолдерами:

```bash
export DAAS_DATABASE_URL=postgres://daas_core:change-me@127.0.0.1:5432/daas?sslmode=disable
export DAAS_MIGRATOR_DATABASE_URL=postgres://daas_migrator:change-me@127.0.0.1:5432/daas?sslmode=disable
export DAAS_RABBITMQ_URL=amqp://daas:change-me@127.0.0.1:5672/
export DAAS_TOKEN_ENCRYPTION_KEY=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=
go run ./cmd/core
```

Перед `GET /healthz` процесс применяет миграции. База и три роли должны быть доступны по DSN выше.

`AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=` это 32 нулевых байта в base64, пример длины, не настоящий ключ. Свой ключ: `openssl rand -base64 32`.

## Deploy-токен

Необязательный `deploy_token` при `POST /api/v1/tenants` шифруется пакетом `internal/platform/crypto`, алгоритм AES-256-GCM.

- Ключ версии 1: `DAAS_TOKEN_ENCRYPTION_KEY`.
- Предыдущий ключ: `DAAS_TOKEN_ENCRYPTION_KEY_PREVIOUS`. Если переменная не задана, предыдущего ключа нет, и для расшифровки он не вызывается.
- В `deploy_token_ciphertext` лежит `v1:` и base64 от 12 байт nonce (`crypto/rand`), ciphertext и tag (последние 16 байт). Префикс `v1:` - версия формата, не версия ключа.
- `Encrypt` пишет `deploy_token_key_version=1`. AAD - 16 байт UUID тенанта, поэтому ciphertext нельзя перенести в строку другого тенанта.
- Пустой токен после обрезки пробелов оставляет обе колонки пустыми.

Публичные ответы тенанта содержат только `id`, `name` и `deploy_token_set`. Токена, ключа и ciphertext в них нет.

`GET /api/v1/tenants` отдаёт живых тенантов объектом `{"items":[...]}`. В OpenAPI у `listTenants` нет `limit` и `cursor`, поэтому query пагинации список не режет. Порядок: имя по возрастанию, затем `id`. Удалённый тенант в список не входит.

`GET /api/v1/tenants/{tenantId}` для несуществующего или удалённого тенанта даёт 404 `TENANT_NOT_FOUND`. Невалидный UUID в пути даёт 400 `VALIDATION_ERROR` и `details.field=tenantId`.

`POST /api/v1/tenants` обрезает пробелы у имени. Пустое имя - 400 `VALIDATION_ERROR`, `details.field=name`. Имя длиннее 120 символов отклоняется так же. Повтор живого имени в организации `default` - 409 `CONFLICT`, текст `Имя уже занято`. Необязательный `deploy_token` тоже обрезается: пустая строка не пишет ciphertext, и `deploy_token_set` равен false. Непустой токен шифруется, ответ 201, `deploy_token_set` равен true.

`PATCH /api/v1/ops/tenants/{tenantId}` меняет только поля, которые есть в JSON. Пустое тело равно `{}` и ничего не меняет. `name` обрезается по тем же правилам, занятое имя - 409. Непустой `deploy_token` заменяет ciphertext и ставит версию ключа 1. Пустая строка токена секрет не стирает. `clear_deploy_token=true` обнуляет ciphertext и версию: ответ 200 и `deploy_token_set=false`. Вместе с непустым `deploy_token` это 400 `VALIDATION_ERROR`.

`DELETE /api/v1/ops/tenants/{tenantId}` отвечает 204 без тела. В одной транзакции тенант и его сервисы получают `deleted_at`. У сервисов снимаются алиасы и узел графа вида `service`, строки `doc_section` удаляются, у интеграций, где сервис был целью, `target_service_id` становится пустым. Для каждого живого сервиса-источника вне этого тенанта ставится `job.resolve`: если активный resolve уже есть, ему ставится `rerun_requested`, иначе создаются job `queued` и строка outbox `job.resolve`. Повторный DELETE и следующий GET дают 404 `TENANT_NOT_FOUND`. Имя удалённого тенанта можно занять снова.

На каждом ответе, включая 404, есть заголовок `X-Trace-Id` в формате UUID.

`GET /internal/tenants/{tenantId}/git-credential` предназначен analyzer внутри сети compose. Ответ `{"token":"<plaintext>"}` или `{"token":null}`. Core этот путь обслуживает. Крайний Nginx его не публикует: в ADR-0006 у прокси есть `location /internal/ { return 404; }`.

Чтение идёт так. Если версия ключа в колонке равна 1 и текущий ключ открыл ciphertext, предыдущий ключ не вызывается и строка не переписывается. Если текущий ключ не открыл и предыдущий ключ задан, тот же запрос пробует предыдущий и в этой транзакции записывает новый ciphertext текущим ключом. Колонка остаётся 1. Если в базе уже лежит версия 0, чтение идёт предыдущим ключом и сразу переписывает строку в версию 1. Если не открыл ни один заданный ключ, ответ 500 и код `TOKEN_DECRYPT_FAILED`, текст `Токен не расшифрован`. Ciphertext и версия ключа не меняются. Токен, ключ шифрования и ciphertext в структурный лог не пишутся.

```bash
curl -sS -X POST http://127.0.0.1:8080/api/v1/tenants \
  -H 'Content-Type: application/json' \
  -d '{"name":"shop","deploy_token":"sample-token"}'
```

Ответ 201, `deploy_token_set` равен true, подстроки `sample-token` в теле нет.

```bash
curl -sS http://127.0.0.1:8080/api/v1/tenants
curl -sS -X PATCH http://127.0.0.1:8080/api/v1/ops/tenants/TENANT_ID \
  -H 'Content-Type: application/json' \
  -d '{"clear_deploy_token":true}'
curl -sS -X DELETE http://127.0.0.1:8080/api/v1/ops/tenants/TENANT_ID
```

Список не содержит ciphertext. PATCH отвечает 200 и `deploy_token_set=false`. DELETE отвечает 204, следующий GET этого id - 404.

## Сервисы

`POST /api/v1/tenants/{tenantId}/services` создаёт сервис. В одной транзакции пишутся сам сервис, ручные ссылки, группы логов и имена env с `source=manual`, job `kind=init` в статусе `queued`, брокерная строка outbox `job.init` (`exchange=daas.jobs`, `state=pending`) и отдельная SSE-строка `job.queued` (`state=published`). Пустой массив не создаёт строк. Алиас, равный имени этого же сервиса, отдельной строкой не пишется. Повтор одного алиаса в теле схлопывается в одну строку. Ответ 202:

```json
{"service_id":"...","job_id":"...","target_branch":"","target_branch_source":"default","status":"queued"}
```

`repo_url` обязан быть `https://` без пробелов или `file:///demo/...`. Подстрока `..` не проходит pattern OpenAPI, её отклоняет core до записи: 400 `VALIDATION_ERROR`, `details.field=repo_url`. `repo_path` с `..` или с префиксом `./` даёт 400 и `details.field=repo_path`. Схема `http` тоже даёт 400 и `details.field=repo_url`.

Пустой `target_branch` сохраняется пустой строкой, `target_branch_source=default`. Непустая ветка сохраняется как есть, source `explicit`. Ветка с пробелом или с `..` даёт 400 и `details.field=target_branch`.

Алиас уникален внутри тенанта: он не совпадает с именем или алиасом другого живого сервиса этого тенанта. Иначе 409 `CONFLICT`, `details.field=aliases`, текст `Алиас уже занят`, строка сервиса не создаётся. Такой же алиас в другом тенанте допустим. Если имя нового сервиса совпало с именем или алиасом соседа, ответ 409 `CONFLICT`, текст `Имя уже занято`, без `details.field`. Нет тенанта или он удалён - 404 `TENANT_NOT_FOUND`.

Дубль ручного `key_env` по имени, дубль ссылки по url или дубль группы логов по паре system и selector дают 400 `VALIDATION_ERROR` и `details.field` этой коллекции.

`GET /api/v1/tenants/{tenantId}/services` отдаёт живых сервисов. `limit` от 1 до 100, если параметра нет, берётся 100. Порядок по `id` по возрастанию. `cursor` это id последнего элемента предыдущей страницы, эта строка в следующую страницу не входит. В теле есть `items` и `next_cursor`: id последнего элемента страницы или `null`, если страница последняя. Удалённый сервис в список не входит. Нет тенанта - 404 `TENANT_NOT_FOUND`.

`DELETE /api/v1/ops/services/{serviceId}` отвечает 204 без тела. В одной транзакции сервис получает `deleted_at`, строки `service_alias` удаляются, узел графа вида `service` удаляется, у интеграций, где сервис был целью, `target_service_id` становится пустым. Для каждого живого сервиса-источника, кроме самого удаляемого, ставится `job.resolve`. Если активный resolve уже есть, новая строка не создаётся, а действующей ставится `rerun_requested`. Иначе создаются job `queued` и строка outbox `job.resolve` в `daas.jobs`. Строки `doc_section` при удалении сервиса остаются: их снимает удаление тенанта. Повторный DELETE даёт 404 `SERVICE_NOT_FOUND`, текст `Сервис не найден`. Имя и алиас удалённого сервиса можно занять снова.

`GET /api/v1/services/{serviceId}/passport` собирает паспорт одного живого сервиса: шапку, алиасы, стек, базы, брокеры, группы логов, ссылки и имена env. В выборку входят и `source=manual`, и `source=auto`. Значения переменных в ответе нет: в `key_env` только `name`, `description` и `source`. Таблица `service_key_env` колонки значения не имеет. Отпечатки, ciphertext deploy-токена и чужие сервисы в этот ответ не попадают. Списки пустые, а не null. Порядок устойчивый: алиасы по имени, стек по `name`, базы по движку и имени, брокеры по виду и имени, группы логов, ссылки и env сначала `manual`, затем `auto`, потом по естественному ключу. `staleness_reason` и `last_documented_sha` равны null, пока анализатор их не записал. Порог устаревания этот запрос не считает.

Нет сервиса, сервис удалён или его тенант удалён: 404 `SERVICE_NOT_FOUND`, текст `Сервис не найден`. Невалидный UUID даёт 400 `VALIDATION_ERROR` и `details.field=serviceId`. Паспорт другого сервиса, в том числе в другом тенанте, читается только по его собственному id и не содержит строк соседа.

`PATCH /api/v1/ops/services/{serviceId}` отвечает 200 и тем же паспортом. Поля, которых нет в JSON, не меняются. Пустое тело `{}` ничего не меняет. Переданный `log_groups` заменяет все manual-группы сервиса и не трогает auto. Так же работают `links` и `key_env`. Пустой массив снимает manual-строки и оставляет auto. `aliases` заменяет набор целиком: алиас, равный имени этого сервиса, не пишется, повтор схлопывается. Конфликт с именем или алиасом другого живого сервиса этого тенанта даёт 409 `CONFLICT`, `details.field=aliases`, текст `Алиас уже занят`, прежний набор остаётся. Такой же алиас в другом тенанте допустим. Непустой `target_branch` сохраняется как есть и ставит `target_branch_source=explicit`. Ветка с пробелом или с `..` даёт 400 и `details.field=target_branch`. Имя env, которое уже занято строкой auto этого сервиса, даёт 400 `VALIDATION_ERROR` и `details.field=key_env`: auto не затирается. PATCH не ставит job и не пишет outbox.

```bash
curl -sS -X POST http://127.0.0.1:8080/api/v1/tenants/TENANT_ID/services \
  -H 'Content-Type: application/json' \
  -d '{"name":"checkout","repo_url":"https://github.com/example/checkout","aliases":["checkout-svc"],"log_groups":[{"system":"loki","selector":"app=checkout"}],"links":[],"key_env":[{"name":"CHECKOUT_URL","description":"адрес витрины"}]}'
curl -sS 'http://127.0.0.1:8080/api/v1/tenants/TENANT_ID/services?limit=100'
curl -sS http://127.0.0.1:8080/api/v1/services/SERVICE_ID/passport
curl -sS -X PATCH http://127.0.0.1:8080/api/v1/ops/services/SERVICE_ID \
  -H 'Content-Type: application/json' \
  -d '{"log_groups":[{"system":"manual","selector":"app=new","description":"новая группа"}],"target_branch":"develop"}'
curl -sS -X DELETE http://127.0.0.1:8080/api/v1/ops/services/SERVICE_ID
```

## Разделы

`GET /api/v1/services/{serviceId}/sections` отдаёт оглавление живого сервиса. В элементе есть `slug`, `title`, `parent_slug` и `position`. Тела `body_md` в списке нет. Порядок: `position` по возрастанию, затем `slug`. У сервиса без разделов ответ 200 и `{"items":[]}`.

`GET /api/v1/services/{serviceId}/sections/{slug}` отдаёт текущий раздел из `doc_section`: `body_md`, `body_hash`, `commit_sha` и `source_refs`. Это тело текущей версии. История его не подменяет, даже если последний снимок отличается. `source_refs` идёт по пути, затем по `start_line` и `end_line`. Пустой список ссылок это `[]`, не null. `parent_slug` и `commit_sha` равны null, если колонка пустая.

`GET /api/v1/services/{serviceId}/sections/{slug}/versions` отдаёт снимки `doc_section_version` от новых к старым. У каждой версии есть `id`, `slug`, `title`, `body_md`, `commit_sha`, `source` и `created_at`. `source` это `init`, `update`, `reanalyze` или `diagnose`. При равном `created_at` раньше идёт больший UUID. Раздел без снимков отвечает 200 и пустым `items`. Отдельного чтения одной версии по id в OpenAPI нет: тело каждой версии лежит в этом списке.

Нет сервиса, сервис удалён или его тенант удалён: 404 `SERVICE_NOT_FOUND`, текст `Сервис не найден`. Строки `doc_section` после удаления сервиса остаются в базе, но эти три запроса их не отдают. Нет slug: 404 `SECTION_NOT_FOUND`, текст `Раздел не найден`, и для тела, и для списка версий. Невалидный UUID даёт 400 `VALIDATION_ERROR` и `details.field=serviceId`. Slug вне шаблона `^[a-z0-9][a-z0-9-]{0,80}$` даёт 400 и `details.field=slug`.

Разделы другого сервиса, в том числе в другом тенанте, читаются только по его id. Оглавление, тело и версии соседа в ответ не попадают.

Успешное чтение пишет структурный лог: `trace_id`, `tenant_id`, `service_id`, для раздела ещё `slug`, для списков `count`. Тело Markdown и секреты в лог не пишутся.

```bash
curl -sS http://127.0.0.1:8080/api/v1/services/SERVICE_ID/sections
curl -sS http://127.0.0.1:8080/api/v1/services/SERVICE_ID/sections/overview
curl -sS http://127.0.0.1:8080/api/v1/services/SERVICE_ID/sections/overview/versions
```

Проверка:

```bash
curl -sS http://127.0.0.1:8080/healthz
curl -sS http://127.0.0.1:8080/readyz
```

`GET /healthz` не ходит в Postgres, RabbitMQ и Qdrant. Ответ `{"status":"ok"}`. На каждом ответе есть заголовок `X-Trace-Id` (UUID).

`GET /readyz` выполняет `SELECT 1`, открывает AMQP и запрашивает `GET {DAAS_QDRANT_URL}/collections`. Если зависимость недоступна, ответ 503 и код `NOT_READY`. Текст ошибки на русском, без DSN и без ключей. Поле `details` пустой объект. Недоступный Postgres даёт сообщение `Postgres недоступен`.

## Граф

`GET /api/v1/graph` не отдаёт координаты. В узлах все `graph_node` живых сервисов, а также stub, database и broker. Узел сервиса или владельца с `deleted_at` и узел удалённого тенанта в ответ не входят. Узел `database` получает `parent_id` узла сервиса-владельца. У stub `tenant_id` пустой. Кандидаты `ambiguous` идут по `service_id` по возрастанию.

Ребро не хранится в базе. Core группирует активные интеграции: источник - узел сервиса `source_service_id`, цель - `target_node_id`, а если он пуст, узел сервиса `target_service_id`. Ключ пары - меньший uuid узла и больший, `id` ребра равен `{min}:{max}`. `bidirectional=true`, если внутри пары есть интеграции в обе стороны. Иначе стрелка идёт от фактического источника к цели. `badge` считает активные интеграции пары по `http`, `grpc`, `broker` и `db`. Неактивные строки не входят.

`ui_state=confirmed`, только если каждая интеграция пары `high`. Иначе `assumed`. У самой интеграции `ui_state=confirmed` только при `high`. Фронтенд правило не пересчитывает.

Query `tenant_id` узлы не фильтрует. `foreign=true`, если он задан и `tenant_id` узла другой, в том числе пустой. Без query у всех узлов `foreign=false`.

`GET /api/v1/graph/pairs/{sourceServiceId}/{targetNodeId}/integrations` возвращает интеграции этой пары и тот же `ui_state` ребра. Первый параметр может быть id узла или id сервиса-источника, второй - id узла цели. Нет такой линии - 404 `SERVICE_NOT_FOUND`, текст `Пара не найдена`.

`GET /api/v1/services/{serviceId}/integrations` отдаёт активные интеграции, где сервис источник или цель, включая цель-узел базы или брокера этого сервиса. Нет живого сервиса - 404 `Сервис не найден`.

`GET /api/v1/services/{serviceId}/impact` обходит активные рёбра в ширину в обе стороны. Глубина query `depth` от 1 до 5. Если параметра нет, берётся `DAAS_IMPACT_DEPTH` (по умолчанию 3). Повторный приход в узел не увеличивает глубину. В ответе не больше 200 узлов, при упоре `truncated=true`. Заглушка приходит с `service_id=null` и `stub_key`. У сервиса без узла графа список пустой. Нет сервиса - 404 `SERVICE_NOT_FOUND`.

```bash
curl -sS 'http://127.0.0.1:8080/api/v1/graph?tenant_id=TENANT_ID'
curl -sS http://127.0.0.1:8080/api/v1/graph/pairs/SOURCE_SERVICE_ID/TARGET_NODE_ID/integrations
curl -sS http://127.0.0.1:8080/api/v1/services/SERVICE_ID/integrations
curl -sS 'http://127.0.0.1:8080/api/v1/services/SERVICE_ID/impact?depth=3'
```

## Ошибки HTTP

Любой ответ со статусом 400 и выше - JSON-конверт. `X-Trace-Id` есть и на ошибке.

```json
{
  "error": {
    "code": "VALIDATION_ERROR",
    "message": "Поле name обязательно",
    "details": {"field": "name"}
  }
}
```

`details` всегда объект. Стек, пароль, DSN и текст драйвера в ответ не попадают. Код `INTERNAL` для клиента всегда текст `Внутренняя ошибка` и пустой `details`. В лог при этом пишется `trace_id`, без значения паники и без секрета.

Коды и статусы взяты из спеки `errors.md`: `VALIDATION_ERROR` 400, `TENANT_NOT_FOUND` 404, `SERVICE_NOT_FOUND` 404, `SECTION_NOT_FOUND` 404, `JOB_NOT_FOUND` 404, `STUB_NOT_FOUND` 404, `DLQ_NOT_FOUND` 404, `CONFLICT` 409, `EVENT_ID_EXPIRED` 409, `SERVICE_NOT_READY` 409, `BRANCH_MISMATCH` 409, `JOB_NOT_RETRYABLE` 409, `JOB_NOT_CANCELLABLE` 409, `DIFF_TOO_LARGE` 413, `NOT_READY` 503, `TOKEN_DECRYPT_FAILED` 500, `INTERNAL` 500.

Если обработчик или маршрутизатор записал статус без конверта, тело всё равно заменяется конвертом. Неизвестный путь даёт 404, код `SERVICE_NOT_FOUND` и текст `Ресурс не найден`: отдельного кода маршрута в контракте нет. Доменный конверт, который обработчик записал сам (`TENANT_NOT_FOUND` и остальные), не подменяется. Метод, которого нет у зарегистрированного пути, даёт 405 и код `VALIDATION_ERROR` с текстом `Метод не поддерживается`. Статус 422 тоже становится `VALIDATION_ERROR`. Паника и прочий статус 500 становятся `INTERNAL`.

Тело и query маршрутов из OpenAPI проверяются до обработчика. Ошибка одного поля кладёт `details.field`. Несколько полей сразу дают `VALIDATION_ERROR` без `details.field`.

Имя тенанта не передано:

```bash
curl -sS -D - -X POST http://127.0.0.1:8080/api/v1/tenants \
  -H 'Content-Type: application/json' \
  -d '{}'
```

Ответ 400, код `VALIDATION_ERROR`, `details.field` равен `name`. Корректное тело создаёт тенанта и, если `deploy_token` после обрезки пробелов не пуст, пишет ciphertext с префиксом `v1:`. В ответе секрета нет.

Лог пишется в stdout одним JSON-объектом на строку. Обязательные поля: `ts` (RFC3339Nano, UTC), `level`, `service` (`core`), `msg`. Уровень задаёт `DAAS_LOG_LEVEL`.

Если обязательной переменной нет или ключ не декодируется в 32 байта, процесс пишет одну строку с `msg` `CONFIG_INVALID` и завершается с кодом 1.

## Диспетчер outbox

Единственный публикатор доменных событий - `internal/platform/outbox`. Анализатор и остальные процессы в RabbitMQ эти события не отправляют. Строку пишет тот процесс, который меняет данные, в той же транзакции. После коммита триггер `outbox_notify` шлёт `NOTIFY outbox`. Диспетчер слушает этот канал и дополнительно проходит цикл раз в секунду.

За цикл он берёт не больше 50 брокерных строк `state=pending` с `routing_key` и `available_at <= now()`, блокирует их `SELECT ... FOR UPDATE SKIP LOCKED` и публикует payload в обмен и routing key строки. Для `daas.retry` в AMQP-свойство `expiration` кладётся `expiration_ms` (`10000`, `30000`, `120000` или `600000`). Успех ставит `state=published` и `published_at`. SSE-строки уже лежат как `published` и в брокер не идут. Незакоммиченная вставка не видна, откат транзакции ничего не публикует.

Если брокер не принял сообщение, счётчик `attempts` растёт, строка остаётся `pending` и будет взята следующим циклом. На пятой неудаче строка становится `failed`. Если `aggregate_type=job` и job ещё `queued`, job переходит в `failed` с кодом `OUTBOX_PUBLISH_FAILED`. Job в `running` диспетчер не трогает. Отмена контекста обрывает цикл: незавершённая пачка не помечается опубликованной.

Клиент `internal/platform/rabbit` перед публикацией объявляет обмены `daas.jobs`, `daas.retry`, `daas.dlx` и очереди из AsyncAPI `daas-rabbitmq.yaml`. Отдельной переменной окружения для размера пачки и периода нет: 50 и 1 секунда заданы ADR-0010. Ошибка брокера в лог пишется без URL и без пароля.

## Операции job

Админка читает задачи и ставит четыре мутации из ADR-0023. Других пишущих ручек job нет.

`GET /api/v1/ops/jobs` отдаёт `{"items":[...]}`. В OpenAPI у `listJobs` нет `limit` и `cursor`, поэтому список не режется страницами. Фильтры необязательные и складываются: `service_id` (UUID) и `status` (`batching`, `queued`, `running`, `waiting_llm`, `succeeded`, `failed`, `cancelled`). Неизвестный status даёт 400 `VALIDATION_ERROR`. Порядок: `created_at` по убыванию, затем `id`. Элемент это схема `Job`: идентификаторы, kind, status, attempt, `force_full_reanalysis`, шаги и поля, которые могут быть null: sha, коды ошибок, `token_usage`, `diagnose_report`. Пустой список это `{"items":[]}`.

`GET /api/v1/ops/jobs/{jobId}` отдаёт ту же схему `Job`. Шаги идут в порядке пайплайна: `project_map`, `modules`, `api`, `integrations`, `documentation`, `chunks`. `diagnose_report` это объект JSON или null. Массив и любое другое значение, которое не объект, в ответе становятся null. Нет строки: 404 `JOB_NOT_FOUND`, текст `Задача не найдена`.

`POST /api/v1/ops/jobs/{jobId}/retry` только из `failed`. В одной транзакции: `status=queued`, `attempt` на 1 больше, `error_code` становится NULL, `error_message` не меняется. В outbox пишется строка `exchange=daas.jobs`, `routing_key=job.{kind}`, `state=pending`, без `expiration_ms`. Пауза `daas.retry` здесь не ставится. Payload совпадает со схемой AsyncAPI этого ключа. `attempt` и `trace_id` берутся из этого запроса. Для `update` в payload входят `base_sha`, `head_sha`, `commit_shas` по `position` и `force_full_reanalysis`. Для `index`, если в outbox уже был payload этого job, повтор сохраняет чанки и меняет attempt. Если прежнего payload нет, пишется запасной `IndexJob`: `embedding_source=bge_m3`, пустые `upserts` и `deletes`, `full_rebuild=false`. Ответ 202 и схема `Job`. Если `attempt` уже 5, ответ 409 `JOB_NOT_RETRYABLE`, текст `Попытки задачи исчерпаны`, строка не меняется. Другой статус, включая `succeeded`, тоже 409 `JOB_NOT_RETRYABLE`, текст `Повторить можно только failed job`.

`POST /api/v1/ops/services/{serviceId}/reanalyze` и `POST /api/v1/ops/jobs/{jobId}/reanalyze` создают новый job `kind=reanalyze`, `status=queued`, `attempt=1` и outbox `job.reanalyze`. Ответ 202, схема `ServiceAccepted`: `service_id`, `job_id`, `status`, `target_branch`, `target_branch_source`. Активный reanalyze этого сервиса (статусы `batching`, `queued`, `running`, `waiting_llm`) даёт 409 `CONFLICT`, текст `Активный реанализ уже есть`. `failed`, `succeeded` и `cancelled` не мешают новому. Нет сервиса, сервис удалён или его тенант удалён: 404 `SERVICE_NOT_FOUND`. Нет исходного job: 404 `JOB_NOT_FOUND`.

`POST /api/v1/ops/jobs/{jobId}/diagnose` создаёт job `kind=diagnose` тем же правилом. Активный диагноз даёт 409 `CONFLICT`, текст `Активный диагноз уже есть`. Активный reanalyze диагноз не блокирует: это другой kind. Ответ 202 и `ServiceAccepted`.

`POST /api/v1/ops/jobs/{jobId}/cancel` только из `batching` и `queued`. Статус становится `cancelled`. Строки `job_commit` этого job удаляются, строки другого job и `job_file` остаются. После удаления тот же sha можно записать снова. Ответ 200 и схема `Job`. В брокер ничего не пишется: опубликованное сообщение воркер игнорирует, если к началу обработки статус уже `cancelled`. Другой статус, включая `running`, даёт 409 `JOB_NOT_CANCELLABLE`, текст `Отменить можно только batching или queued`. Статус и коммиты при отказе не меняются.

Чтение и мутация пишут структурный лог с `msg` `ops`, полями `op`, `trace_id`, а для одной задачи ещё `job_id` и `service_id`. У списка в логе есть `count`. Payload, diff и секреты в лог не попадают.

```bash
curl -sS 'http://127.0.0.1:8080/api/v1/ops/jobs?service_id=SERVICE_ID&status=failed'
curl -sS http://127.0.0.1:8080/api/v1/ops/jobs/JOB_ID
curl -sS -X POST http://127.0.0.1:8080/api/v1/ops/jobs/JOB_ID/retry
curl -sS -X POST http://127.0.0.1:8080/api/v1/ops/services/SERVICE_ID/reanalyze
curl -sS -X POST http://127.0.0.1:8080/api/v1/ops/jobs/JOB_ID/reanalyze
curl -sS -X POST http://127.0.0.1:8080/api/v1/ops/jobs/JOB_ID/diagnose
curl -sS -X POST http://127.0.0.1:8080/api/v1/ops/jobs/JOB_ID/cancel
```

## Приёмник q.dlq

`internal/ops` читает очередь `q.dlq` (prefetch 1) и в одной транзакции пишет `dlq_message` со статусом `open` и строку `consumer_inbox`. Потребитель - `dlq-ingest`. Ключ `message_id` - hex SHA-256 канонического JSON payload: UTF-8, ключи объектов отсортированы на всех уровнях, порядок массивов сохранён, разделители `,` и `:` без пробелов.

Повтор того же payload не создаёт вторую строку `dlq_message`: в inbox остаётся тот же sha256. `queue_name` равен `q.dlq`, `routing_key` берётся из `origin_routing_key` конверта `DlqEnvelope`. `job_id` заполняется, только если такой job есть. Битый payload не возвращается в очередь. Сбой записи возвращает сообщение брокеру. Обрыв чтения повторяется через секунду, пока контекст не отменён. Тело payload и текст `error_message` в лог не пишутся.

Ручки retry и discard записей DLQ подключаются следующей задачей. Повтор failed job описан выше и в эту очередь не пишет. Reaper тоже ещё не запущен.

## Резолвер

`internal/resolver` читает очередь `q.resolve` с prefetch 4. Сообщение это `ResolveJob`: `job_id`, `service_id`, `attempt` от 1 до 5 и `trace_id`. Воркер сначала ставит job в `running` и пишет `heartbeat_at`, затем подтверждает сообщение брокеру и считает цели. Пока расчёт идёт, heartbeat обновляется раз в 15 секунд. Битый payload не возвращается в очередь. Сбой записи до подтверждения возвращает сообщение брокеру. Обрыв чтения повторяется через секунду.

`service_id` это сервис X. Один job делает два шага и идемпотентен: повтор не создаёт второе ребро той же пары, того же kind и того же топика.

1. Разрешить активные интеграции, где X источник. `kind=db` не меняется: цель уже стоит на узле database. Пустой `target_alias` и kind `http` или `grpc` ищут живой сервис с тем же отпечатком `kind+value`, кроме самого источника. Сначала тенант источника. Один в своём тенанте даёт ребро на него. Ноль в своём и ровно один во всех даёт межтенантное ребро. Два и больше дают stub `ambiguous=true`, ключ `fingerprint:{kind}:{value}`, подпись `неоднозначно`, кандидатов в `graph_node_candidate` по `service_id` по возрастанию. Случайный выбор запрещён. Нет совпадений: stub `{kind}:{value}` с подписью `не инициализирован`. Совпадение отпечатка без контракта ставит `confidence=medium`. Контракт, `peer_confirmed` или хост, равный имени или алиасу цели, оставляют `high`. Для неоднозначного отпечатка `high` опускается до `medium`.
2. Во всех тенантах пересчитать чужие интеграции, чей алиас, отпечаток или ключ заглушки совпал с именем, алиасом или отпечатком X. Для брокера интеграция X с `direction=in` на топике T и протоколе P снимает заглушку producer `topic:T` того же протокола и ставит ребро producer к X.

Если `target_alias` не пустой, отпечаток эту ветку не перебивает. Поиск идёт среди живых сервисов, кроме источника: алиас или имя в тенанте источника, и только если там пусто, по всем тенантам. Один в своём тенанте останавливает поиск. Ровно один чужой даёт межтенантное ребро и `confidence=high`. Два и больше дают stub `alias:{token}`, `ambiguous=true`, подпись `неоднозначно`. Уже стоящий `high` становится `medium`, `medium` и `low` не поднимаются.

`kind=broker` и `direction=out` ищет не владельца отпечатка, а живые сервисы с активной интеграцией того же `fingerprint`, того же `broker_protocol`, `kind=broker` и `direction=in`. Ноль consumer даёт stub `topic:{fingerprint}` с подписью `не инициализирован`. Два и больше consumer дают по ребру на каждого: это fan-out, не `ambiguous`. Свой сервис из кандидатов исключается. Если активный resolve источника уже есть, новая строка job не создаётся: действующей ставится `rerun_requested`. Резолвер перед `succeeded` сбрасывает флаг и проходит список ещё раз.

Замена stub, на который больше никто не ссылается, удаляет узел и пишет SSE `resolver.stub.replaced` с payload `{"stub_key","service_id"}`, `state=published`. Узел сервиса-цели создаётся, если его ещё нет.

`GET /api/v1/ops/stubs` отдаёт узлы `kind=stub`. `foreign` в этом списке false: query `tenant_id` у маршрута нет. `stale` берётся из узла и повторный resolve его не сбрасывает. На графе при query `tenant_id` заглушка с пустым `tenant_id` приходит с `foreign=true`.

`POST /api/v1/ops/stubs/{nodeId}/link` с телом `{"service_id"}` перенаправляет активные интеграции этой заглушки на сервис. Ответ `{"linked":N}`. Уверенность и `peer_confirmed` не меняются. Нет узла kind=stub: 404 `STUB_NOT_FOUND`. Нет живого сервиса: 404 `SERVICE_NOT_FOUND`. Вторая заглушка остаётся.

```bash
curl -sS http://127.0.0.1:8080/api/v1/ops/stubs
curl -sS -X POST http://127.0.0.1:8080/api/v1/ops/stubs/NODE_ID/link \
  -H 'Content-Type: application/json' \
  -d '{"service_id":"SERVICE_ID"}'
```

Часы `DAAS_CLOCK_NOW` резолвер не читает. Порог свежести коммита считает reaper, ещё не запущенный. Пока узел `stale` выставлен в базе, resolve его сохраняет.

## Локальные проверки

Нужны Go 1.23.12, golangci-lint v1.64.8, python3, git и diff.

Линтер (набор `errcheck`, `govet`, `staticcheck`, `revive`, `ineffassign`, `unused`, `gofmt`, `goimports`, таймаут 5m):

```bash
golangci-lint run --timeout 5m
```

Unit-тесты и порог 80% statements. `TestMigrate` применяет схему на чистом PostgreSQL 16, для него нужен суперпользователь в `DAAS_TEST_DATABASE_URL`. Диспетчер, приёмник `q.dlq` и резолвер `q.resolve` дополнительно ждут RabbitMQ в `DAAS_TEST_RABBITMQ_URL`:

```bash
export DAAS_TEST_DATABASE_URL=postgres://daas:change-me@127.0.0.1:5432/daas?sslmode=disable
export DAAS_TEST_RABBITMQ_URL=amqp://daas:change-me@127.0.0.1:5672/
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

Одна архитектура для локального запуска. Без обязательных переменных контейнер завершается с кодом 1.

```bash
docker build -t daas-core .
docker run --rm -p 8080:8080 \
  -e DAAS_DATABASE_URL=postgres://daas_core:change-me@postgres:5432/daas?sslmode=disable \
  -e DAAS_MIGRATOR_DATABASE_URL=postgres://daas_migrator:change-me@postgres:5432/daas?sslmode=disable \
  -e DAAS_RABBITMQ_URL=amqp://daas:change-me@rabbitmq:5672/ \
  -e DAAS_TOKEN_ENCRYPTION_KEY=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA= \
  daas-core
```

## Спека

`spec.lock` закрепляет репозиторий и тег `spec-v1.1`. Этот тег указывает на коммит `d7f6d5f42efe3c87972eedfd7292d527f94e3192`.
