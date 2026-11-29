#!/usr/bin/env bash
set +x
set -Eeuo pipefail

readonly release_store="/opt/nebula-api-releases"

for name in \
  DOPPLER_TOKEN \
  DEPLOY_SSH_HOST \
  DEPLOY_SSH_PORT \
  DEPLOY_SSH_USER \
  DEPLOY_SSH_PASSWORD \
  DEPLOY_SSH_KNOWN_HOSTS; do
  if [[ -z "${!name:-}" ]]; then
    printf 'Required deployment secret is missing: %s\n' "$name" >&2
    exit 1
  fi
done

if [[ ! "$DEPLOY_SSH_HOST" =~ ^[A-Za-z0-9._:-]+$ ]]; then
  printf 'DEPLOY_SSH_HOST contains unsupported characters\n' >&2
  exit 1
fi
if [[ ! "$DEPLOY_SSH_PORT" =~ ^[0-9]+$ ]] || ((DEPLOY_SSH_PORT < 1 || DEPLOY_SSH_PORT > 65535)); then
  printf 'DEPLOY_SSH_PORT must be an integer from 1 to 65535\n' >&2
  exit 1
fi
if [[ ! "$DEPLOY_SSH_USER" =~ ^[a-z_][a-z0-9_-]*$ ]]; then
  printf 'DEPLOY_SSH_USER is not a valid Linux username\n' >&2
  exit 1
fi
temporary_directory="$(mktemp -d)"
trap 'rm -rf -- "$temporary_directory"' EXIT
known_hosts_file="$temporary_directory/known_hosts"
printf '%s\n' "$DEPLOY_SSH_KNOWN_HOSTS" >"$known_hosts_file"
chmod 600 "$known_hosts_file"

export SSHPASS="$DEPLOY_SSH_PASSWORD"
ssh_options=(
  -p "$DEPLOY_SSH_PORT"
  -o BatchMode=no
  -o ConnectTimeout=15
  -o ServerAliveInterval=30
  -o ServerAliveCountMax=20
  -o IdentitiesOnly=yes
  -o LogLevel=ERROR
  -o PreferredAuthentications=password
  -o PubkeyAuthentication=no
  -o StrictHostKeyChecking=yes
  -o "UserKnownHostsFile=$known_hosts_file"
)
remote="$DEPLOY_SSH_USER@$DEPLOY_SSH_HOST"

runner_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)"
commit="$(git -C "$runner_root" rev-parse HEAD)"
[[ "$commit" =~ ^([a-f0-9]{40}|[a-f0-9]{64})$ ]]
package="$temporary_directory/release.tar.gz"
git -C "$runner_root" archive --format=tar "$commit" | gzip -c >"$package"
read -r checksum _ < <(sha256sum -- "$package")
[[ "$checksum" =~ ^[a-f0-9]{64}$ ]]

incoming="$(/usr/bin/env -u DOPPLER_TOKEN sshpass -e ssh "${ssh_options[@]}" "$remote" \
  "umask 077; mkdir -p -- '$release_store/incoming' '$release_store/releases' &&
   mktemp -d '$release_store/incoming/$commit-XXXXXXXX'")"
release_id="${incoming##*/}"
if [[ "$incoming" != "$release_store/incoming/$release_id" || ! "$release_id" =~ ^$commit-[A-Za-z0-9]{8}$ ]]; then
  printf 'Remote did not return a valid staging directory\n' >&2
  exit 1
fi
/usr/bin/env -u DOPPLER_TOKEN sshpass -e ssh "${ssh_options[@]}" "$remote" \
  "umask 077; cat > '$incoming/release.tar.gz.part'" <"$package"

candidate="$release_store/releases/$release_id"
printf '%s\n' "$DOPPLER_TOKEN" | /usr/bin/env -u DOPPLER_TOKEN sshpass -e ssh "${ssh_options[@]}" "$remote" "
  set -eu
  umask 077
  cd '$incoming'
  if ! printf '%s  %s\n' '$checksum' release.tar.gz.part | sha256sum --check --status; then
    printf 'Staged release archive checksum verification failed\n' >&2
    exit 1
  fi
  mkdir source
  tar -xzf release.tar.gz.part -C source --no-same-owner --no-same-permissions
  test -s source/VERSION
  test -s source/compose.production.yaml
  test -s source/deploy/docker-default-seccomp-v26.1.4-enosys.json
  test -s source/scripts/deploy.sh
  mv -T -- source '$candidate'
  rm -f -- release.tar.gz.part
  IFS= read -r DOPPLER_TOKEN
  export DOPPLER_TOKEN
  exec bash '$candidate/scripts/fetch-production-configuration.sh' bash '$candidate/scripts/deploy.sh' deploy '$commit'
"
