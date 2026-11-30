#!/usr/bin/env bash
set -Eeuo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
frpc_pid=""
cleanup() {
    if [[ -n "$frpc_pid" ]]; then
        kill "$frpc_pid" 2>/dev/null || true
        wait "$frpc_pid" 2>/dev/null || true
    fi
    rm -rf "$work"
}
trap cleanup EXIT

failure=0

run_guard() {
    local log="$1"
    shift
    set +e
    "$@" >"$log" 2>&1
    local status=$?
    set -e
    printf '%s' "$status"
}

expect_reject() {
    local label="$1" log="$2" expected="$3" output status
    shift 3
    status="$(run_guard "$log" "$@")"
    output="$(cat "$log")"
    if [[ "$status" != 1 ]] || ! grep -Fq '本机开发前端拒绝启动' <<<"$output" ||
        { [[ -n "$expected" ]] && ! grep -Fq -- "$expected" <<<"$output"; }; then
        printf 'FAIL %s status=%s expected-text=%s\n' "$label" "$status" "$expected" >&2
        cat "$log" >&2
        failure=1
        return
    fi
    printf 'PASS %s rejected with readable Chinese guidance\n' "$label"
}

expect_pass() {
    local label="$1" log="$2" status
    shift 2
    status="$(run_guard "$log" "$@")"
    if [[ "$status" != 0 ]]; then
        printf 'FAIL %s status=%s\n' "$label" "$status" >&2
        cat "$log" >&2
        failure=1
        return
    fi
    printf 'PASS %s accepted\n' "$label"
}

mkdir -p "$work/single" "$work/nested/child" "$work/dir-include/conf.d" \
    "$work/glob/fragments" "$work/safe" "$work/home-empty"

cat >"$work/public.toml" <<'EOF'
[[proxies]]
name = "MegaFlowAI-api-platform"
type = "tcp"
localPort = 25555
remotePort = 25555
EOF

cat >"$work/numeric.toml" <<'EOF'
[[proxies]]
name = "numeric-forms"
type = "tcp"
localPort = 25_555
remotePort = 0x63d3
tls.enable = true

[[proxies]]
name = "binary-and-plus"
type = "tcp"
localPort = 0b110001111010011
remotePort = +25555
EOF

cat >"$work/other.toml" <<'EOF'
[[proxies]]
name = "MegaFlowAI-other-project"
type = "tcp"
localPort = 25554
remotePort = 25554
EOF

cat >"$work/single/main.toml" <<'EOF'
serverAddr = "127.0.0.1"
includes = ["child.toml"]
EOF
cat >"$work/single/child.toml" <<'EOF'
[[proxies]]
name = "leak"
type = "tcp"
localPort = 25555
remotePort = 25555
EOF

cat >"$work/nested/main.toml" <<'EOF'
includes = ["child/child.toml"]
EOF
cat >"$work/nested/child/child.toml" <<'EOF'
includes = ["grandchild.toml"]
EOF
cat >"$work/nested/child/grandchild.toml" <<'EOF'
[[proxies]]
localPort = "25555"
remotePort = 25555
transport.tls.enable = true
EOF

cat >"$work/missing.toml" <<'EOF'
includes = ["missing-child.toml"]
EOF

cat >"$work/dir-include/main.toml" <<'EOF'
includes = ["conf.d"]
EOF
cat >"$work/dir-include/conf.d/leak.toml" <<'EOF'
[[proxies]]
localPort = 25555
remotePort = 25555
EOF

cat >"$work/glob/main.toml" <<'EOF'
includes = ["fragments/*.toml"]
EOF
cat >"$work/glob/fragments/leak.toml" <<'EOF'
[[proxies]]
localPort = [25555]
remotePort = [25555]
transport.tls.enable = true
EOF

cat >"$work/safe/main.toml" <<'EOF'
includes = ["child.toml"]
EOF
cat >"$work/safe/child.toml" <<'EOF'
[[proxies]]
name = "other"
localPort = 25554
remotePort = 25554
EOF

expect_reject 'direct public TOML' "$work/direct.log" 'remote/TLS' \
    env LAB_25555_GUARD_ONLY=1 LAB_FRPC_CONFIG="$work/public.toml" \
    sh "$repo/frontend/lab-maintenance/start.sh"

expect_pass 'lab deployment explicitly allowed' "$work/allowed.log" \
    env LAB_25555_GUARD_ONLY=1 LAB_25555_ALLOW_PUBLIC=1 LAB_FRPC_CONFIG="$work/public.toml" \
    sh "$repo/frontend/lab-maintenance/start.sh"

expect_reject 'numeric separator and hex forms' "$work/numeric.log" 'remote/TLS' \
    env LAB_25555_GUARD_ONLY=1 LAB_FRPC_CONFIG="$work/numeric.toml" \
    sh "$repo/frontend/lab-maintenance/start.sh"

expect_pass 'unrelated direct proxy' "$work/other.log" \
    env LAB_25555_GUARD_ONLY=1 LAB_FRPC_CONFIG="$work/other.toml" \
    sh "$repo/frontend/lab-maintenance/start.sh"

expect_reject 'single include with public child' "$work/single.log" 'child.toml' \
    env LAB_25555_GUARD_ONLY=1 LAB_FRPC_CONFIG="$work/single/main.toml" \
    sh "$repo/frontend/lab-maintenance/start.sh"

expect_reject 'nested include with quoted 25555' "$work/nested.log" 'grandchild.toml' \
    env LAB_25555_GUARD_ONLY=1 LAB_FRPC_CONFIG="$work/nested/main.toml" \
    sh "$repo/frontend/lab-maintenance/start.sh"

expect_reject 'missing include fails closed' "$work/missing.log" 'missing-child.toml' \
    env LAB_25555_GUARD_ONLY=1 LAB_FRPC_CONFIG="$work/missing.toml" \
    sh "$repo/frontend/lab-maintenance/start.sh"

expect_reject 'directory include scans nested files' "$work/dir-include.log" 'conf.d' \
    env LAB_25555_GUARD_ONLY=1 LAB_FRPC_CONFIG="$work/dir-include/main.toml" \
    sh "$repo/frontend/lab-maintenance/start.sh"

expect_reject 'glob include with array and TLS values' "$work/glob.log" 'fragments' \
    env LAB_25555_GUARD_ONLY=1 LAB_FRPC_CONFIG="$work/glob/main.toml" \
    sh "$repo/frontend/lab-maintenance/start.sh"

expect_pass 'unrelated included proxy' "$work/safe.log" \
    env LAB_25555_GUARD_ONLY=1 LAB_FRPC_CONFIG="$work/safe/main.toml" \
    sh "$repo/frontend/lab-maintenance/start.sh"

expect_reject 'explicit public exposure declaration' "$work/declared.log" 'LAB_25555_FRP_EXPOSED' \
    env LAB_25555_GUARD_ONLY=1 LAB_25555_FRP_EXPOSED=1 \
    sh "$repo/frontend/lab-maintenance/start.sh"

expect_reject 'missing explicit configuration fails closed' "$work/missing-explicit.log" 'missing-explicit.toml' \
    env LAB_25555_GUARD_ONLY=1 LAB_FRPC_CONFIG="$work/missing-explicit.toml" \
    sh "$repo/frontend/lab-maintenance/start.sh"

cp /bin/sleep "$work/frpc"
chmod 0755 "$work/frpc"
"$work/frpc" 30 &
frpc_pid=$!
sleep 0.2
expect_reject 'frpc process without readable config' "$work/frpc-no-config.log" 'frpc 进程' \
    env -u LAB_FRPC_CONFIG -u FRPC_CONFIG HOME="$work/home-empty" LAB_25555_GUARD_ONLY=1 \
    sh "$repo/frontend/lab-maintenance/start.sh"
expect_pass 'frpc process with readable unrelated config' "$work/frpc-safe.log" \
    env -u LAB_FRPC_CONFIG -u FRPC_CONFIG HOME="$work/home-empty" LAB_FRPC_CONFIG="$work/safe/child.toml" \
    LAB_25555_GUARD_ONLY=1 sh "$repo/frontend/lab-maintenance/start.sh"

kill "$frpc_pid" 2>/dev/null || true
wait "$frpc_pid" 2>/dev/null || true
frpc_pid=""
expect_pass 'no frpc process and no config' "$work/no-frpc.log" \
    env -u LAB_FRPC_CONFIG -u FRPC_CONFIG HOME="$work/home-empty" LAB_25555_GUARD_ONLY=1 \
    sh "$repo/frontend/lab-maintenance/start.sh"

if (( failure != 0 )); then
    exit 1
fi

printf 'Public-entry guard tests passed\n'

