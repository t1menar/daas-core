# T-CORE-004
- status: done
- spec: spec-v1.1
- pr:
- sha:
- ac: AC-CORE-001, AC-CORE-002, AC-CORE-041, AC-CORE-045
- сделано: API тенантов доведено до catalog.md, OpenAPI и ADR-0023 на коммите d7f6d5f42efe3c87972eedfd7292d527f94e3192. POST /api/v1/tenants обрезает имя и необязательный deploy_token, пустое имя даёт 400 VALIDATION_ERROR, занятое имя - 409 CONFLICT, непустой токен пишется ciphertext через internal/platform/crypto, ответ 201 и deploy_token_set. GET /api/v1/tenants отдаёт живых тенантов по имени, затем по id. У listTenants в OpenAPI нет limit и cursor, query пагинации список не режет. GET /api/v1/tenants/{tenantId} даёт 404 TENANT_NOT_FOUND и 400 на невалидный UUID. В публичных ответах нет секрета и ciphertext. PATCH /api/v1/ops/tenants/{tenantId} меняет только переданные поля: имя, замена токена, clear_deploy_token обнуляет ciphertext. DELETE отвечает 204 и в одной транзакции помечает тенант и сервисы удалёнными, снимает алиасы и узел service, удаляет doc_section, обнуляет target_service_id и ставит job.resolve внешним источникам (активному resolve ставит rerun_requested). Повторный GET даёт 404. На каждом ответе, включая 404, есть X-Trace-Id в формате UUID. spec.lock остаётся на spec-v1.1.
- тесты: unit и интеграция на PostgreSQL 16 для AC-CORE-001, AC-CORE-002, AC-CORE-041, AC-CORE-045, плюс каскад удаления сервиса. bash scripts/check-unit.sh: statements 86.3% при пороге 80%. golangci-lint v1.64.8 чистый. bash scripts/check-contracts.sh совпал со spec-v1.1, коммит d7f6d5f42efe3c87972eedfd7292d527f94e3192.
