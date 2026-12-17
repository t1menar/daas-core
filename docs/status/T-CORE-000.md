# T-CORE-000
- status: done
- spec: spec-v1.0
- pr: https://github.com/t1menar/daas-core/pull/1
- sha:
- ac: AC-CORE-052
- сделано: CI каркаса S0. spec.lock закрепляет тег spec-v1.0 (коммит 95d3278ab1b2dfa1509241699e6b233b986696ac). Сверка migrations/000001_init.up.sql и contracts/routes.txt. Процесс cmd/core отвечает на GET /healthz. Образ multi-stage, пользователь daas uid 10001, CGO выключен. Workflow собирает linux/amd64 и linux/arm64.
- тесты: golangci-lint v1.64.8 чистый; bash scripts/check-unit.sh зелёный (go test ./... и порог 80% statements для internal, кроме internal/platform); bash scripts/check-contracts.sh зелёный на коммите 95d3278ab1b2dfa1509241699e6b233b986696ac; локальный docker build, GET /healthz 200 и status=ok, пользователь daas uid 10001
