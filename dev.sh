#!/usr/bin/env bash
# 开发模式：后端(127.0.0.1:8787) + 流量代理(127.0.0.1:8788) 与 前端 next dev(:3000) 一起跑。
# 前端 /api 反代到后端；Ctrl-C 一并退出。
# 后端默认只绑 IPv4 loopback；要局域网调试需手动改成 -addr 0.0.0.0:8787。
#
# 单二进制（前端内嵌）方式见 README「单二进制」一节，不走这个脚本。
#
# 环境差异提醒：
#   - Windows/Git Bash：127.0.0.1:5432 通常就是宿主 PostgreSQL，config.json 直接可用。
#   - WSL2：独立网络栈，127.0.0.1 打不到 Windows 的 5432；WSL 自建 PostgreSQL 常监听 5433。
#     本脚本会在启动前探测 5433 → 5432 → 15432，命中后自动导出 POJUN_PG_DSN，
#     避免 go run 读到 config.json 里过期的端口而 connection refused。
set -euo pipefail
cd "$(dirname "$0")"

port_open() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }

# ---- 1. 定位 PostgreSQL：优先显式 POJUN_PG_DSN，否则按 WSL/Windows 常见端口探测 ----
if [ -z "${POJUN_PG_DSN:-}" ]; then
  db_port=""
  for p in 5433 5432 15432; do
    if port_open "$p"; then db_port="$p"; break; fi
  done
  if [ -z "$db_port" ]; then
    echo "[dev] 致命：127.0.0.1 的 5433/5432/15432 全部不可达。" >&2
    echo "[dev] 排查：pg_isready -h 127.0.0.1 -p 5432；WSL 内连 Windows 需用网关 IP（ip route show default）。" >&2
    exit 78
  fi
  dsn=$(python3 - "$db_port" <<'PY' 2>/dev/null || true
import json, sys
from urllib.parse import quote
try:
    d = json.load(open("config.json", encoding="utf-8"))["database"]
    u, pw, db = quote(str(d["user"])), quote(str(d.get("password", ""))), quote(str(d["dbname"]))
    ssl = d.get("sslmode", "disable")
    print(f"postgres://{u}:{pw}@127.0.0.1:{sys.argv[1]}/{db}?sslmode={ssl}")
except Exception:
    pass
PY
)
  if [ -z "$dsn" ]; then
    echo "[dev] 致命：解析不到 config.json 的 database 段，请手动 export POJUN_PG_DSN" >&2
    exit 78
  fi
  export POJUN_PG_DSN="$dsn"
  echo "[dev] PG -> 127.0.0.1:${db_port}"
fi

# ---- 1.5 载入本地 .env：LLM 凭据只放这里，不写进脚本、不进仓库 ----
if [ -f .env ]; then
  set -a
  # shellcheck disable=SC1091
  . ./.env
  set +a
  echo "[dev] 已载入 .env"
fi

# WSL 下 config.json 的 skill_dir 是 Windows 写法（D:/pojun/skills），会被拼成
# /mnt/d/pojun/D:/pojun/skills。这里用绝对 POSIX 路径覆盖。
if grep -qiE 'microsoft|wsl' /proc/version 2>/dev/null; then
  export POJUN_SKILL_DIR="$(pwd)/skills"
fi

# ---- 2. 后端端口预检：残留实例会让 go run 直接 bind 失败 ----
for p in 8787 8788; do
  if port_open "$p"; then
    echo "[dev] 致命：127.0.0.1:${p} 已被占用（多半是没退干净的上一轮后端）。" >&2
    echo "[dev] 占用者：" >&2
    ss -lptn 2>/dev/null | awk -v pat=":${p}\$" 'NR>1 && $4 ~ pat' >&2 || true
    echo "[dev] 处置：kill \$(ss -lptnp 2>/dev/null | awk -v pat=':${p}\$' '\$4 ~ pat {match(\$0,/pid=[0-9]+/); print substr(\$0,RSTART+4,RLENGTH-4)}')" >&2
    exit 98
  fi
done

# ---- 3. 前端锁预检：Next.js 16 拒绝同目录第二实例（.next/dev/lock） ----
if [ -f web/.next/dev/lock ]; then
  echo "[dev] 致命：web/.next/dev/lock 存在 —— 已有 next dev 在 $(pwd)/web 运行。" >&2
  echo "[dev] Next.js 16 按目录加锁，换端口也绕不过。先在 Windows 侧结束它：" >&2
  echo "        Get-NetTCPConnection -LocalPort 3000 -State Listen | ForEach-Object { Stop-Process -Id \$_.OwningProcess -Force }" >&2
  exit 99
fi

# ---- 4. 退出时只结束自己拉起的子进程（不用 kill 0，避免连坐调用方 shell） ----
cleanup() {
  local rc=$?
  local pids
  pids=$(jobs -p 2>/dev/null || true)
  if [ -n "$pids" ]; then
    # shellcheck disable=SC2086
    kill $pids 2>/dev/null || true
  fi
  exit "$rc"
}
trap cleanup EXIT INT TERM

# 后端（普通 go run，不内嵌前端）；并发 work agent 数在「系统设置」里配置。
go run ./cmd/pojun -addr 127.0.0.1:8787 -proxy 127.0.0.1:8788 &

# 前端热更新（Next dev server，/api 反代到 :8787）。
( cd web && npm run dev ) &

echo "[dev] 后端 127.0.0.1:8787 / 代理 127.0.0.1:8788 / 前端 http://localhost:3000  (Ctrl-C 退出)"
wait
