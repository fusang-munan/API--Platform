#!/usr/bin/env bash
# Restore into new Docker volumes and isolated containers for a recovery drill.
set -Eeuo pipefail
umask 077
source "$(dirname -- "${BASH_SOURCE[0]}")/backup-release.sh"

if (($# < 3 || $# > 4)); then
  printf 'Usage: %s RESTORE_POINT LOCAL_POSTGRES_IMAGE LOCAL_REDIS_IMAGE [LOCAL_BACKEND_IMAGE_FOR_SCHOOL_TLS]\n' "$0" >&2
  exit 2
fi
point="$(realpath -e -- "$1")"
verify_restore_point "$point" || { printf 'Restore point failed checksum validation\n' >&2; exit 1; }
kind="$(sed -n '1p' "$point/environment.txt")"
postgres_image="$(docker image inspect --format '{{.Id}}' "$2")"
redis_image="$(docker image inspect --format '{{.Id}}' "$3")"
if [[ "$kind" == school ]]; then
  [[ -n "${4:-}" ]] || { printf 'School restore needs the locally installed backend image\n' >&2; exit 2; }
  backend_image="$(docker image inspect --format '{{.Id}}' "$4")"
fi
postgres_security=()
if [[ "$kind" == production ]]; then
  profile="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../deploy" && pwd -P)/docker-default-seccomp-v26.1.4-enosys.json"
  test -s "$profile"
  postgres_security=(--security-opt "seccomp=$profile")
fi

prefix="nebula-recovery-$(date -u +%Y%m%d%H%M%S)-$$"
postgres="$prefix-postgres"
redis="$prefix-redis"
tls_volume="$prefix-maintenance-tls"
printf 'Recovery drill resources use prefix %s\n' "$prefix"
trap 'printf "Recovery drill failed. Inspect only the resources with prefix %s\n" "$prefix" >&2' ERR
for name in "$postgres" "$redis" "$tls_volume"; do
  if docker volume inspect "$name" >/dev/null 2>&1 || docker container inspect "$name" >/dev/null 2>&1; then
    printf 'Recovery drill resource already exists: %s\n' "$name" >&2
    exit 1
  fi
done

docker volume create "$postgres" >/dev/null
docker run --pull never --detach --name "$postgres" --network none \
  "${postgres_security[@]}" \
  --mount "type=volume,src=$postgres,dst=/var/lib/postgresql/data" \
  -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_DB=nebula_restore "$postgres_image" >/dev/null
for _ in {1..60}; do
  if docker exec "$postgres" pg_isready -q -h 127.0.0.1 -U postgres -d nebula_restore; then
    break
  fi
  sleep 2
done
docker exec "$postgres" pg_isready -q -h 127.0.0.1 -U postgres -d nebula_restore
timeout 600s docker exec -i "$postgres" pg_restore --exit-on-error --single-transaction \
  --no-owner --no-privileges -U postgres -d nebula_restore <"$point/postgres.dump"
schema_versions_sql | timeout 30s docker exec -i "$postgres" psql -XqAtw -v ON_ERROR_STOP=1 \
  -U postgres -d nebula_restore | cmp -- "$point/schema-versions.txt" -

docker volume create "$redis" >/dev/null
docker run --pull never --rm -i --network none --user 0:0 \
  --mount "type=volume,src=$redis,dst=/data" --entrypoint sh "$redis_image" -ec '
    test -z "$(ls -A /data)"
    umask 077
    cat > /data/dump.rdb
    chown redis:redis /data/dump.rdb
    redis-check-rdb /data/dump.rdb >/dev/null
  ' <"$point/redis.rdb"
docker run --pull never --detach --name "$redis" --network none \
  --mount "type=volume,src=$redis,dst=/data" "$redis_image" \
  redis-server --appendonly no --dir /data --dbfilename dump.rdb >/dev/null
for _ in {1..60}; do
  if [[ "$(docker exec "$redis" redis-cli PING)" == PONG ]]; then
    break
  fi
  sleep 2
done
[[ "$(docker exec "$redis" redis-cli PING)" == PONG ]]
[[ "$(docker exec "$redis" redis-cli CONFIG SET appendonly yes)" == OK ]]
for _ in {1..60}; do
  persistence="$(docker exec "$redis" redis-cli INFO persistence | tr -d '\r')"
  if grep -Fxq 'aof_enabled:1' <<<"$persistence" &&
      grep -Fxq 'aof_rewrite_in_progress:0' <<<"$persistence" &&
      grep -Fxq 'aof_last_bgrewrite_status:ok' <<<"$persistence" &&
      docker exec "$redis" test -s /data/appendonlydir/appendonly.aof.manifest; then
    break
  fi
  sleep 2
done
docker exec "$redis" test -s /data/appendonlydir/appendonly.aof.manifest
grep -Fxq 'aof_enabled:1' <<<"$persistence"
grep -Fxq 'aof_last_bgrewrite_status:ok' <<<"$persistence"
grep -Fxq 'aof_rewrite_in_progress:0' <<<"$persistence"
docker exec "$redis" redis-cli DBSIZE

if [[ "$kind" == school ]]; then
  docker volume create "$tls_volume" >/dev/null
  docker run --pull never --rm -i --network none --user 0:0 \
    --mount "type=volume,src=$tls_volume,dst=/identity" --entrypoint sh "$backend_image" -ec '
      test -z "$(ls -A /identity)"
      tar -xpf - -C /identity
      test -s /identity/identity.pem
      test "$(stat -c "%u:%g:%a" /identity/identity.pem)" = 10001:10001:600
    ' <"$point/maintenance-tls.tar"
fi

printf 'Recovery drill verified PostgreSQL, Redis and the requested identity artifacts with prefix %s\n' "$prefix"
