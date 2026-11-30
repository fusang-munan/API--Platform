#!/bin/sh
set -eu

# A public TCP forward makes every remote request look local. Refuse to start
# the plaintext lab console when the host exposes 25555 through frpc.
lab_refuse_public_entry() {
    printf '\n%s\n' '本机开发前端拒绝启动：25555 只能监听本机回环地址。' >&2
    printf '检测结果：%s\n' "$1" >&2
    printf '%s\n' \
        '原因：25555 的明文入口经 FRP/端口转发到达时，远端连接的来源会变成回环地址，Host 和 X-Forwarded-* 也能由远端自带；继续靠请求头判断会把公网请求误认为本机。' \
        '修复：删除 frpc 中包含 localPort/local_port = 25555 的代理段，执行 frpc 重载，并在防火墙/安全组关闭公网 25555。' \
        '公网访问改用生产 HTTPS 入口（Cloudflare Tunnel）。本机书签 http://127.0.0.1:25555/ 不受影响。' \
        '边界：本护栏只检查 frpc 配置；ssh -R、iptables DNAT、frps 在别的机器等其它转发方式无法检测。任何把 25555 暴露到公网的做法一律禁止。' >&2
    exit 1
}

lab_config_has_public_mapping() {
    awk '
        {
            line = $0
            sub(/^[[:space:]]+/, "", line)
            if (line == "" || line ~ /^(#|;|\/\/)/) next
            sub(/[[:space:]]#.*/, "", line)
            sub(/[[:space:]];.*/, "", line)
            lower = tolower(line)
            gsub(/_/, "", lower)
            if (lower ~ /(^|[^0-9])0*25555([^0-9]|$)/ || lower ~ /0x63d3/ ||
                lower ~ /0o61723/ || lower ~ /0b110001111010011/) has_value = 1
            if (lower ~ /(remote|tls|prox|proxy|customdomains|subdomain|transport|loadbalancer|plugin)/) remote_semantics = 1
        }
        END { print (has_value && remote_semantics ? "FOUND" : "NONE") }
    ' "$1"
}

lab_extract_includes() {
    awk '
        function add_token(t) {
            sub(/^[[:space:]]+/, "", t)
            sub(/[[:space:]]+$/, "", t)
            gsub(/\[/, "", t)
            gsub(/\]/, "", t)
            gsub(/,/, "", t)
            gsub(/"/, "", t)
            sub(/^-+[[:space:]]*/, "", t)
            if (t != "") {
                print t
                tokens++
            }
        }
        function add_line(s, n, a, i) {
            gsub(/\[/, " ", s)
            gsub(/\]/, " ", s)
            n = split(s, a, /[[:space:],]+/)
            for (i = 1; i <= n; i++) add_token(a[i])
        }
        function bracket_delta(s, i, c, delta) {
            delta = 0
            for (i = 1; i <= length(s); i++) {
                c = substr(s, i, 1)
                if (c == "[") delta++
                else if (c == "]") delta--
            }
            return delta
        }
        {
            line = $0
            sub(/^[[:space:]]+/, "", line)
            if (line == "" || line ~ /^(#|;|\/\/)/) next
            sub(/[[:space:]]#.*/, "", line)
            sub(/[[:space:]];.*/, "", line)
            if (!collecting) {
                if (line ~ /^"?includes?"?[[:space:]]*[:=]/) {
                    include_seen = 1
                    collecting = 1
                    sub(/^[^:=]*[:=][[:space:]]*/, "", line)
                    depth = bracket_delta(line)
                    if (line ~ /^[[:space:]]*$/) {
                        yaml = 1
                        next
                    }
                    if (line ~ /^[[:space:]]*-/) {
                        yaml = 1
                        add_line(line)
                        next
                    }
                    add_line(line)
                    if (depth <= 0) collecting = 0
                }
                next
            }
            if (yaml) {
                if (line ~ /^[[:space:]]*-/) {
                    add_line(line)
                    next
                }
                if (line ~ /^[[:space:]]*$/) next
                collecting = 0
                yaml = 0
                next
            }
            add_line(line)
            depth += bracket_delta(line)
            if (depth <= 0) collecting = 0
        }
        END {
            if (collecting) exit 3
            if (include_seen && tokens == 0) exit 3
        }
    ' "$1"
}

lab_scan_config() {
    lab_file=$1
    lab_depth=$2
    if [ "$lab_depth" -gt 64 ]; then
        lab_refuse_public_entry "frpc includes 嵌套超过 64 层：$lab_file"
    fi
    if [ ! -e "$lab_file" ]; then
        lab_refuse_public_entry "frpc 配置或 include 路径不存在：$lab_file"
    fi
    if [ ! -f "$lab_file" ]; then
        lab_refuse_public_entry "frpc include 目标不是普通文件：$lab_file"
    fi
    if [ ! -r "$lab_file" ]; then
        lab_refuse_public_entry "frpc 配置文件不可读：$lab_file"
    fi
    lab_canonical=$(readlink -f "$lab_file" 2>/dev/null || printf '%s' "$lab_file")
    if grep -Fxq -- "$lab_canonical" "$lab_visited"; then
        lab_refuse_public_entry "frpc includes 形成循环：$lab_file"
    fi
    printf '%s\n' "$lab_canonical" >> "$lab_visited"
    lab_readable_files=$((lab_readable_files + 1))

    lab_mapping=$(lab_config_has_public_mapping "$lab_file" 2>/dev/null) ||
        lab_refuse_public_entry "无法解析 frpc 配置：$lab_file"
    if [ "$lab_mapping" = FOUND ]; then
        lab_refuse_public_entry "frpc 配置 $lab_file 同时包含 25555 与 remote/TLS/代理映射语义。"
    fi

    lab_include_seq=$((lab_include_seq + 1))
    lab_include_list="$lab_state_dir/includes.$lab_include_seq"
    if ! lab_extract_includes "$lab_file" > "$lab_include_list"; then
        lab_refuse_public_entry "无法解析 frpc includes：$lab_file"
    fi

    while IFS= read -r lab_include; do
        [ -n "$lab_include" ] || continue
        case "$lab_include" in
            /*) lab_target="$lab_include" ;;
            *) lab_target="$(dirname "$lab_file")/$lab_include" ;;
        esac
        lab_matched=0
        for lab_match in $lab_target; do
            lab_matched=1
            if [ -d "$lab_match" ]; then
                if [ ! -r "$lab_match" ] || [ ! -x "$lab_match" ]; then
                    lab_refuse_public_entry "frpc include 目录不可读：$lab_match"
                fi
                lab_directory_seq=$((lab_directory_seq + 1))
                lab_directory_list="$lab_state_dir/directory.$lab_directory_seq"
                if ! find "$lab_match" -type f -print > "$lab_directory_list"; then
                    lab_refuse_public_entry "无法扫描 frpc include 目录：$lab_match"
                fi
                if [ ! -s "$lab_directory_list" ]; then
                    lab_refuse_public_entry "frpc include 目录为空：$lab_match"
                fi
                while IFS= read -r lab_child; do
                    lab_scan_config "$lab_child" $((lab_depth + 1))
                done < "$lab_directory_list"
            elif [ -f "$lab_match" ]; then
                lab_scan_config "$lab_match" $((lab_depth + 1))
            else
                lab_refuse_public_entry "frpc include 路径不存在或不可读：$lab_target"
            fi
        done
        if [ "$lab_matched" -eq 0 ]; then
            lab_refuse_public_entry "frpc include 通配符没有匹配文件：$lab_target"
        fi
    done < "$lab_include_list"
    rm -f "$lab_include_list"
}

case "$(printf '%s' "${LAB_25555_FRP_EXPOSED:-}" | tr '[:upper:]' '[:lower:]')" in
    1|true|yes|frp|public|tcp)
        lab_refuse_public_entry '环境变量 LAB_25555_FRP_EXPOSED 明确声明 25555 已通过 FRP/端口转发暴露到公网。'
        ;;
esac

# The lab host intentionally publishes 25555 through frpc. compose.local.yaml
# sets this flag for that deployment only; local development leaves it unset.
lab_public_allowed=0
case "$(printf '%s' "${LAB_25555_ALLOW_PUBLIC:-}" | tr '[:upper:]' '[:lower:]')" in
    1|true|yes|lab|frp) lab_public_allowed=1 ;;
esac

lab_state_dir=$(mktemp -d "${TMPDIR:-/tmp}/nebula-25555-guard.XXXXXX") ||
    lab_refuse_public_entry '无法创建 frpc 护栏临时目录。'
trap 'rm -rf "$lab_state_dir"' EXIT HUP INT TERM
lab_visited="$lab_state_dir/visited"
: > "$lab_visited"
lab_include_seq=0
lab_directory_seq=0
lab_readable_files=0

if [ "$lab_public_allowed" -eq 0 ]; then
lab_explicit_paths="${LAB_FRPC_CONFIG:-${FRPC_CONFIG:-}}"
lab_explicit=0
if [ -n "$lab_explicit_paths" ]; then
    lab_explicit=1
    lab_candidates="$(printf '%s' "$lab_explicit_paths" | tr ':' '\n')"
else
    lab_candidates="$(printf '%s\n' \
        '/etc/frp/frpc.toml' \
        '/etc/frp/frpc.ini' \
        '/etc/frp/frpc.yaml' \
        '/etc/frp/frpc.yml' \
        '/etc/frp/frpc.json' \
        '/etc/frp/conf.d' \
        '/etc/frpc/frpc.toml' \
        '/etc/frpc/frpc.ini' \
        '/etc/frpc/frpc.yaml' \
        '/etc/frpc/frpc.yml' \
        '/etc/frpc/frpc.json' \
        '/etc/frpc/conf.d' \
        '/etc/frpc.toml' \
        '/etc/frpc.ini' \
        '/run/frp/frpc.toml' \
        '/run/frpc/frpc.toml' \
        '/config/frpc.toml' \
        '/host-frp/frpc.toml' \
        '/data/home/lab_proj/frp_0.62.0_linux_amd64/frpc.toml' \
        '/data/home/lab_proj/frp_0.62.0_linux_amd64/frpc.ini' \
        '/data/home/lab_proj/frp_0.62.0_linux_amd64/conf.d' \
        "${HOME:-/root}/.config/frp/frpc.toml" \
        "${HOME:-/root}/.config/frpc/frpc.toml")"
fi

while IFS= read -r lab_candidate; do
    [ -n "$lab_candidate" ] || continue
    if [ -d "$lab_candidate" ]; then
        if [ ! -r "$lab_candidate" ] || [ ! -x "$lab_candidate" ]; then
            lab_refuse_public_entry "frpc 配置目录不可读：$lab_candidate"
        fi
        lab_directory_seq=$((lab_directory_seq + 1))
        lab_directory_list="$lab_state_dir/directory.$lab_directory_seq"
        if ! find "$lab_candidate" -type f -print > "$lab_directory_list"; then
            lab_refuse_public_entry "无法扫描 frpc 配置目录：$lab_candidate"
        fi
        if [ -s "$lab_directory_list" ]; then
            while IFS= read -r lab_file; do
                lab_scan_config "$lab_file" 0
            done < "$lab_directory_list"
        elif [ "$lab_explicit" -eq 1 ]; then
            lab_refuse_public_entry "显式指定的 frpc 配置目录为空：$lab_candidate"
        fi
    elif [ -f "$lab_candidate" ]; then
        lab_scan_config "$lab_candidate" 0
    elif [ "$lab_explicit" -eq 1 ]; then
        lab_refuse_public_entry "显式指定的 frpc 配置不存在或不可读：$lab_candidate"
    fi
done <<EOF
$lab_candidates
EOF

lab_frpc_running=0
for lab_comm in /proc/[0-9]*/comm; do
    [ -r "$lab_comm" ] || continue
    lab_process_name=$(cat "$lab_comm" 2>/dev/null || true)
    if [ "$lab_process_name" = "frpc" ]; then
        lab_frpc_running=1
        break
    fi
done
if [ "$lab_frpc_running" -eq 1 ] && [ "$lab_readable_files" -eq 0 ]; then
    lab_refuse_public_entry '检测到本机 frpc 进程，但没有找到任何可读的 frpc 配置；无法确认 25555 是否被映射，拒绝启动。'
fi

else
    printf '\n%s\n' '注意：LAB_25555_ALLOW_PUBLIC 已设置，跳过 25555 的 frpc 扫描。' >&2
    printf '%s\n' '该开关只用于实验室部署：25555 由实验室机器的 frpc 映射到公网。' >&2
fi

rm -rf "$lab_state_dir"
case "${LAB_25555_GUARD_ONLY:-}" in
    1|true|yes) exit 0 ;;
esac

source_config=/etc/nginx/conf.d/default.conf
generated_config=/tmp/lab-maintenance-http.conf

# Guard the substitutions so changes to the shared site fail visibly.
if [ "$(grep -cE '^[[:space:]]+listen 8080;[[:space:]]*$' "$source_config")" -ne 1 ] ||
   [ "$(grep -cE '^[[:space:]]+proxy_pass http://backend:8080;[[:space:]]*$' "$source_config")" -ne 2 ] ||
   [ "$(grep -cE '^[[:space:]]+proxy_set_header Host \$host;[[:space:]]*$' "$source_config")" -ne 2 ] ||
   [ "$(grep -cE '^[[:space:]]+proxy_set_header X-Forwarded-Proto \$scheme;[[:space:]]*$' "$source_config")" -ne 2 ]; then
    echo "Lab frontend configuration no longer matches the shared Nginx site" >&2
    exit 1
fi

umask 077
sed -e '/^[[:space:]]*listen 8080;[[:space:]]*$/c\
  listen 127.0.0.1:8081 proxy_protocol;\
  set_real_ip_from 127.0.0.1;\
  real_ip_header proxy_protocol;' \
    -e 's|proxy_pass http://backend:8080;|proxy_pass http://lab_http_backend;|' \
    -e 's|proxy_set_header Host \$host;|proxy_set_header Host $http_host;|' \
    -e 's|proxy_set_header X-Forwarded-Proto \$scheme;|proxy_set_header X-Forwarded-Proto $lab_http_proto;|' \
    "$source_config" > "$generated_config"

exec "$@"
