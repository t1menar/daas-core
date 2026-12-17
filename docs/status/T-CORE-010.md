# T-CORE-010
- status: done
- spec: spec-v1.1
- pr: https://github.com/t1menar/daas-core/pull/4
- sha:
- ac: AC-CORE-028, AC-CORE-044
- сделано: единый JSON-конверт ошибок HTTP. Любой статус 400 и выше, включая 404, 405, 422, 413, 500 и панику, возвращает код, русское сообщение и объект details. Стек, DSN и секреты в ответ и в лог паники не попадают. INTERNAL для клиента всегда "Внутренняя ошибка". Коды и статусы совпадают с errors.md и ErrorCode в OpenAPI. Тело и query маршрутов контракта проверяются до обработчика: одно поле кладётся в details.field. POST /api/v1/tenants без name даёт 400 VALIDATION_ERROR и details.field=name. GET /readyz при недоступном Postgres даёт 503 NOT_READY и текст "Postgres недоступен". spec.lock остаётся на spec-v1.1 (коммит d7f6d5f42efe3c87972eedfd7292d527f94e3192).
- тесты: golangci-lint v1.64.8 чистый; go test ./internal/platform/httpx и ./cmd/core зелёные; go test ./... зелёный кроме TestMigrate (локально нет PostgreSQL, остальные тесты пакета postgres зелёные); bash scripts/check-contracts.sh зелёный на коммите d7f6d5f42efe3c87972eedfd7292d527f94e3192. Job unit и image в CI проверяют TestMigrate и сборку linux/amd64 и linux/arm64.
