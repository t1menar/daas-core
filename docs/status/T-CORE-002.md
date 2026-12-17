# T-CORE-002
- status: done
- spec: spec-v1.1
- pr: https://github.com/t1menar/daas-core/pull/3
- sha:
- ac: AC-CORE-054
- сделано: golang-migrate v4 при старте core применяет pending-миграции ролью daas_migrator из DAAS_MIGRATOR_DATABASE_URL, затем слушает HTTP. SQL вкомпилирован из migrations. 000001_init.up.sql совпадает с docs/data/postgres-ddl.sql тега spec-v1.1 после снятия строк BEGIN; и COMMIT;. spec.lock переведён на spec-v1.1 (коммит d7f6d5f42efe3c87972eedfd7292d527f94e3192). Down удаляет таблицы, функции и enum. Ошибка миграции пишется структурным логом без пароля и DSN, код выхода 1.
- тесты: go test ./...; bash scripts/check-unit.sh с DAAS_TEST_DATABASE_URL на PostgreSQL 16.16 (TestMigrate: up, повторный up, down, up снова, сид organization, GRANT); TestMigrateSQLMatchesSpec против spec.lock; golangci-lint v1.64.8; bash scripts/check-contracts.sh на коммите d7f6d5f42efe3c87972eedfd7292d527f94e3192; docker buildx linux/amd64 и linux/arm64; контейнер uid 10001, без env код 1 и CONFIG_INVALID, с DSN мигратора лог migrate version=1 и GET /healthz status=ok
