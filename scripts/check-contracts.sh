#!/usr/bin/env bash
# Сверяет миграцию и contracts/routes.txt с тегом или sha из spec.lock.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

if [[ ! -f spec.lock ]]; then
  echo "spec.lock не найден" >&2
  exit 1
fi

repo=""
tag=""
sha=""
seen_repo=0
seen_tag=0
seen_sha=0
while IFS= read -r line || [[ -n "$line" ]]; do
  line="${line%$'\r'}"
  case "$line" in
    "")
      continue
      ;;
    repo=*)
      seen_repo=$((seen_repo + 1))
      repo="${line#repo=}"
      ;;
    tag=*)
      seen_tag=$((seen_tag + 1))
      tag="${line#tag=}"
      ;;
    sha=*)
      seen_sha=$((seen_sha + 1))
      sha="${line#sha=}"
      ;;
    *)
      echo "spec.lock: неизвестная строка" >&2
      exit 1
      ;;
  esac
done < spec.lock

if [[ "$seen_repo" -ne 1 || -z "$repo" ]]; then
  echo "spec.lock: нужна одна строка repo=" >&2
  exit 1
fi
case "$repo" in
  https://github.com/*) ;;
  *)
    echo "spec.lock: repo= должен быть https://github.com/..." >&2
    exit 1
    ;;
esac
if [[ "$seen_tag" -gt 1 || "$seen_sha" -gt 1 ]]; then
  echo "spec.lock: повтор tag= или sha=" >&2
  exit 1
fi
if [[ "$seen_tag" -eq 1 && "$seen_sha" -eq 1 ]]; then
  echo "spec.lock: допустим только tag= или только sha=" >&2
  exit 1
fi
if [[ "$seen_tag" -eq 0 && "$seen_sha" -eq 0 ]]; then
  echo "spec.lock: нет tag= и нет sha=" >&2
  exit 1
fi
if [[ "$seen_tag" -eq 1 && -z "$tag" ]]; then
  echo "spec.lock: пустой tag=" >&2
  exit 1
fi
if [[ "$seen_sha" -eq 1 && ${#sha} -lt 40 ]]; then
  echo "spec.lock: sha= должен быть полным" >&2
  exit 1
fi

export GIT_TERMINAL_PROMPT=0

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

resolve_expected() {
  if [[ -n "$tag" ]]; then
    local peeled
    peeled="$(git ls-remote "$repo" "refs/tags/${tag}^{}" | awk 'NR==1 { print $1 }')"
    if [[ -n "$peeled" ]]; then
      printf '%s\n' "$peeled"
      return
    fi
    git ls-remote "$repo" "refs/tags/${tag}" | awk 'NR==1 { print $1 }'
    return
  fi
  printf '%s\n' "$sha"
}

spec_dir=""
if [[ -f "$root/spec/docs/data/postgres-ddl.sql" && -f "$root/spec/docs/contracts/openapi/daas-core.yaml" ]]; then
  spec_dir="$root/spec"
else
  spec_dir="$tmp/spec"
  if [[ -n "$tag" ]]; then
    git -c advice.detachedHead=false clone --quiet --depth 1 --branch "$tag" "$repo" "$spec_dir"
  else
    git init -q "$spec_dir"
    git -C "$spec_dir" remote add origin "$repo"
    git -C "$spec_dir" fetch --depth 1 origin "$sha"
    git -C "$spec_dir" checkout --detach --quiet FETCH_HEAD
  fi
fi

expected="$(resolve_expected)"
actual="$(git -C "$spec_dir" rev-parse HEAD)"
if [[ -z "$expected" || "$actual" != "$expected" ]]; then
  echo "каталог спеки ($actual) не совпадает с spec.lock ($expected)" >&2
  exit 1
fi
if [[ -n "$tag" ]]; then
  echo "spec.lock: tag=$tag commit=$actual"
else
  echo "spec.lock: sha=$actual"
fi

mkdir -p "$tmp/expected"
python3 - "$spec_dir" "$tmp/expected" <<'PY'
import sys
from pathlib import Path

spec = Path(sys.argv[1])
dest = Path(sys.argv[2])
ddl_path = spec / "docs/data/postgres-ddl.sql"
openapi_path = spec / "docs/contracts/openapi/daas-core.yaml"
ddl = ddl_path.read_text(encoding="utf-8")
kept = []
for line in ddl.splitlines(keepends=True):
    if line.rstrip("\r\n") in {"BEGIN;", "COMMIT;"}:
        continue
    kept.append(line)
(dest / "000001_init.up.sql").write_text("".join(kept), encoding="utf-8")

methods = {"get", "post", "put", "patch", "delete", "head", "options", "trace"}
raw = openapi_path.read_text(encoding="utf-8")
path = None
in_paths = False
routes = []
for line in raw.splitlines():
    line = line.rstrip()
    if line == "paths:":
        in_paths = True
        path = None
        continue
    if in_paths and line and not line.startswith(" "):
        in_paths = False
        path = None
    if not in_paths:
        continue
    if line.startswith("  /") and line.endswith(":") and not line.startswith("   "):
        path = line[2:-1]
        continue
    if path and line.startswith("    ") and not line.startswith("     ") and line.endswith(":"):
        name = line.strip()[:-1]
        if name in methods:
            routes.append(f"{name.upper()} {path}")
(dest / "routes.txt").write_text("\n".join(routes) + ("\n" if routes else ""), encoding="utf-8")
if not routes:
    raise SystemExit("в OpenAPI нет маршрутов")
PY

status=0
diff -u "$tmp/expected/000001_init.up.sql" "$root/migrations/000001_init.up.sql" || status=1
diff -u "$tmp/expected/routes.txt" "$root/contracts/routes.txt" || status=1
if [[ "$status" -ne 0 ]]; then
  echo "контракты не совпали со спекой" >&2
  exit "$status"
fi
echo "контракты совпали"
