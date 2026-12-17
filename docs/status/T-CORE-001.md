# T-CORE-001
- status: done
- spec: spec-v1.0
- pr: https://github.com/t1menar/daas-core/pull/2
- sha:
- ac: AC-CORE-053
- сделано: каркас S1. Конфиг только из env, при отсутствии обязательной переменной или неверном ключе выход 1 и одна строка лога CONFIG_INVALID. Секреты и пароль DSN в лог не попадают. slog JSON с полями ts, level, service, msg. GET /healthz не трогает зависимости и отвечает 200 status=ok. GET /readyz проверяет Postgres (SELECT 1), AMQP и GET {qdrant}/collections. Дерево пакетов и migrations/000001_init.down.sql соответствуют packages.md.
- тесты: go test ./..., bash scripts/check-unit.sh (порог 80% statements для internal, кроме internal/platform), golangci-lint v1.64.8, bash scripts/check-contracts.sh, docker buildx linux/amd64 и linux/arm64
