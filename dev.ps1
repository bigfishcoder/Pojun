# 开发模式（Windows 原生）：后端 127.0.0.1:8787 + 流量代理 127.0.0.1:8788 + 前端 next dev(:3000)。
# 替代 dev.sh，不依赖 WSL。后端只绑 IPv4 loopback；要局域网调试改成 -addr 0.0.0.0:8787。
#
# 前置：
#   1. PostgreSQL 在 127.0.0.1:5432 跑着（config.json 的 database 段指向它）
#   2. 已装 Git for Windows（agent 的 Bash 工具靠它执行 POSIX 命令）
#   3. .env 存在（LLM 凭据只放那里，不进仓库）
$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot

function Test-Port([int]$Port) {
    try {
        $c = New-Object System.Net.Sockets.TcpClient
        $c.Connect('127.0.0.1', $Port)
        $c.Close()
        return $true
    } catch { return $false }
}

# ---- 1. 载入 .env ----
if (Test-Path '.env') {
    Get-Content '.env' | ForEach-Object {
        if ($_ -match '^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$') {
            [Environment]::SetEnvironmentVariable($matches[1], $matches[2].Trim(), 'Process')
        }
    }
    Write-Host '[dev] .env loaded'
}

# ---- 2. 数据库可达性（loopback 正常应 <10ms；过慢先查 Npcap Loopback Adapter 是否启用）----
if (Test-Path 'config.json') {
    $db = (Get-Content 'config.json' -Raw | ConvertFrom-Json).database
    $dbHost = if ($db.host) { $db.host } else { '127.0.0.1' }
    $dbPort = if ($db.port) { [int]$db.port } else { 5432 }
    $sw = [Diagnostics.Stopwatch]::StartNew()
    try {
        $c = New-Object System.Net.Sockets.TcpClient
        $c.Connect($dbHost, $dbPort)
        $c.Close()
        $sw.Stop()
        if ($sw.ElapsedMilliseconds -gt 300) {
            Write-Host ("[dev] WARN: {0}:{1} 握手 {2}ms（异常慢）。检查 Npcap Loopback Adapter：" -f $dbHost, $dbPort, [int]$sw.Elapsed.TotalMilliseconds) -ForegroundColor Yellow
            Write-Host '        Disable-NetAdapter -Name "以太网 2" -Confirm:$false   # 需管理员'
        } else {
            Write-Host ("[dev] PG {0}:{1} ok ({2}ms)" -f $dbHost, $dbPort, [int]$sw.Elapsed.TotalMilliseconds)
        }
    } catch {
        Write-Host ("[dev] FATAL: 连不上 PostgreSQL {0}:{1} — {2}" -f $dbHost, $dbPort, $_.Exception.Message) -ForegroundColor Red
        exit 78
    }
}

# ---- 3. 后端二进制 ----
if (-not (Test-Path '.\pojun.exe')) {
    Write-Host '[dev] pojun.exe 不存在，开始编译…'
    $env:CGO_ENABLED = '0'
    try { go build -o pojun.exe ./cmd/pojun } finally { Remove-Item Env:CGO_ENABLED -ErrorAction SilentlyContinue }
    if (-not (Test-Path '.\pojun.exe')) { Write-Host '[dev] FATAL: 编译失败' -ForegroundColor Red; exit 1 }
}

# ---- 4. 端口预检 ----
foreach ($p in 8787, 8788) {
    if (Test-Port $p) {
        $owner = (Get-NetTCPConnection -LocalPort $p -State Listen -ErrorAction SilentlyContinue | Select-Object -First 1).OwningProcess
        Write-Host ("[dev] FATAL: 127.0.0.1:{0} 已被占用 (pid={1})。先停掉它：" -f $p, $owner) -ForegroundColor Red
        Write-Host ("        Stop-Process -Id {0} -Force" -f $owner)
        exit 98
    }
}
if (Test-Port 3000) {
    $owner = (Get-NetTCPConnection -LocalPort 3000 -State Listen -ErrorAction SilentlyContinue | Select-Object -First 1).OwningProcess
    Write-Host ("[dev] FATAL: 端口 3000 已被占用 (pid={0})，Next.js 按目录加锁，换端口也起不来。" -f $owner) -ForegroundColor Red
    Write-Host ("        Stop-Process -Id {0} -Force" -f $owner)
    exit 99
}

# ---- 5. 启动 ----
$backend = Start-Process -FilePath '.\pojun.exe' `
    -ArgumentList '-addr', '127.0.0.1:8787', '-proxy', '127.0.0.1:8788' `
    -WorkingDirectory $PSScriptRoot -NoNewWindow -PassThru

$frontend = Start-Process -FilePath 'cmd.exe' `
    -ArgumentList '/c', 'npm run dev' `
    -WorkingDirectory (Join-Path $PSScriptRoot 'web') -NoNewWindow -PassThru

Write-Host '[dev] 后端 127.0.0.1:8787 / 代理 127.0.0.1:8788 / 前端 http://localhost:3000  (Ctrl-C 退出)'

try {
    Wait-Process -Id $backend.Id, $frontend.Id
} finally {
    foreach ($procId in @($backend.Id, $frontend.Id)) {
        Stop-Process -Id $procId -Force -ErrorAction SilentlyContinue
    }
}
