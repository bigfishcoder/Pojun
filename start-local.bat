@echo off
rem Pojun - Windows native launcher (no Docker, no WSL).
rem
rem Usage (double-click or command line):
rem   start-local.bat          free ports, build if needed, start backend + frontend, open console
rem   start-local.bat stop     stop backend and frontend
rem   start-local.bat status   show listeners and /api/health
rem   start-local.bat build    rebuild pojun.exe only
rem   start-local.bat help     this message
rem
rem Requirements:
rem   - Go toolchain (only when pojun.exe has to be built)
rem   - Node.js + npm (frontend)
rem   - PostgreSQL reachable at config.json database.host:port
rem   - Git for Windows (the agent Bash tool needs it)
rem
rem start.bat is the Docker launcher. Both use ports 8787/8788 and cannot run
rem at the same time; this script stops Docker containers first if they hold them.

setlocal EnableExtensions EnableDelayedExpansion
chcp 65001 >nul 2>&1
cd /d "%~dp0"

set "CONSOLE_URL=http://127.0.0.1:3000"
set "HEALTH_URL=http://127.0.0.1:8787/api/health"

if /i "%~1"=="stop"   goto :stop
if /i "%~1"=="status" goto :status
if /i "%~1"=="build"  goto :build
if /i "%~1"=="help"   goto :help
if /i "%~1"=="--help" goto :help

:start
rem -- 1. Free ports. Docker-published ports are held by Docker's own proxy
rem       processes, so the containers are stopped first; after that only
rem       non-Docker leftovers (pojun.exe / node) are killed.
call :stop_docker
call :free_ports

rem -- 2. Load .env (LLM credentials live there, never in the repo).
if exist ".env" (
	for /f "usebackq eol=# tokens=1,* delims==" %%a in (".env") do (
		if not "%%a"=="" if not "%%b"=="" set "%%a=%%b"
	)
	echo [Pojun] .env loaded
) else (
	echo [Pojun] WARN: .env not found - only the DB LLM profile will be used.
)

rem -- 3. Backend binary.
if exist "pojun.exe" goto :have_bin
where go >nul 2>&1
if errorlevel 1 (
	echo [Pojun] pojun.exe missing and Go not found in PATH.
	echo [Pojun] Install Go, or drop a prebuilt pojun.exe next to this script.
	goto :fail
)
echo [Pojun] building pojun.exe (first run) ...
set "CGO_ENABLED=0"
go build -o pojun.exe ./cmd/pojun
set "CGO_ENABLED="
if not exist "pojun.exe" (
	echo [Pojun] build failed.
	goto :fail
)
echo [Pojun] build ok.
:have_bin

rem -- 4. Frontend dependencies.
if exist "web\node_modules" goto :have_deps
echo [Pojun] installing frontend dependencies (first run) ...
pushd web
call npm install
if errorlevel 1 (
	popd
	echo [Pojun] npm install failed.
	goto :fail
)
popd
:have_deps

rem -- 5. Launch backend and frontend. Both write logs under data/ so a crash is
rem       diagnosable after the window is gone.
echo [Pojun] starting backend  127.0.0.1:8787 / proxy 127.0.0.1:8788 ...
powershell -NoProfile -ExecutionPolicy Bypass -Command "Start-Process -FilePath '%~dp0pojun.exe' -ArgumentList '-addr','127.0.0.1:8787','-proxy','127.0.0.1:8788' -WorkingDirectory '%~dp0' -RedirectStandardOutput '%~dp0data\backend.log' -RedirectStandardError '%~dp0data\backend.err.log' -WindowStyle Hidden"

echo [Pojun] starting frontend http://localhost:3000 ...
powershell -NoProfile -ExecutionPolicy Bypass -Command "Start-Process -FilePath 'cmd.exe' -ArgumentList '/c','npm run dev > ..\data\frontend.log 2>&1' -WorkingDirectory '%~dp0web' -WindowStyle Hidden"

rem -- 6. Wait for /api/health.
call :wait_health
if errorlevel 1 (
	echo [Pojun] Backend did not become healthy in time.
	echo [Pojun] Check the minimized "pojun-backend" window for the reason.
	pause
	exit /b 1
)

echo [Pojun] Console: %CONSOLE_URL%
start "" "%CONSOLE_URL%"
echo [Pojun] Started. Run "start-local.bat stop" to shut down (or close both windows).
pause
exit /b 0

:stop
call :stop_docker
call :free_ports
taskkill /f /im pojun.exe >nul 2>&1
echo [Pojun] Stopped.
pause
exit /b 0

:status
echo [Pojun] listeners:
powershell -NoProfile -ExecutionPolicy Bypass -Command "foreach($p in 8787,8788,3000){ $c=Get-NetTCPConnection -LocalPort $p -State Listen -ErrorAction SilentlyContinue; if($c){ $pr=Get-Process -Id $c[0].OwningProcess -ErrorAction SilentlyContinue; Write-Host ('  port '+$p+' LISTEN pid='+$c[0].OwningProcess+' '+$pr.ProcessName) } else { Write-Host ('  port '+$p+' FREE') } }"
echo [Pojun] health:
powershell -NoProfile -ExecutionPolicy Bypass -Command "try { $r=Invoke-WebRequest -UseBasicParsing -Uri '%HEALTH_URL%' -TimeoutSec 3; Write-Host ('  HTTP '+$r.StatusCode+' '+$r.Content) } catch { Write-Host '  unreachable' }"
pause
exit /b 0

:build
where go >nul 2>&1
if errorlevel 1 (
	echo [Pojun] Go not found in PATH.
	pause
	exit /b 1
)
echo [Pojun] building pojun.exe ...
set "CGO_ENABLED=0"
go build -o pojun.exe ./cmd/pojun
set "CGO_ENABLED="
if exist "pojun.exe" ( echo [Pojun] build ok. ) else ( echo [Pojun] build failed. )
pause
exit /b 0

:help
echo Usage:
echo   start-local.bat          start backend + frontend and open %CONSOLE_URL%
echo   start-local.bat stop     stop both
echo   start-local.bat status   show listeners and health
echo   start-local.bat build    rebuild pojun.exe
echo.
echo Native Windows mode: PostgreSQL must be running per config.json.
echo Docker mode is start.bat; the two share ports 8787/8788.
pause
exit /b 0

:fail
echo [Pojun] Startup failed. See the messages above.
pause
exit /b 1

rem ---------------------------------------------------------------------------
rem Stop the Docker stack if it currently holds the ports. The listeners created
rem by Docker are its own proxy processes; only stopping the containers releases
rem them safely.
rem ---------------------------------------------------------------------------
:stop_docker
where docker >nul 2>&1
if errorlevel 1 exit /b 0
docker ps --format "{{.Names}}" 2>nul | findstr /i "pojun-pojun-1" >nul 2>&1
if errorlevel 1 exit /b 0
echo [Pojun] stopping Docker containers to free ports 8787/8788 ...
docker compose -f docker-compose.yml -f docker-compose.windows.yml stop >nul 2>&1
exit /b 0

rem ---------------------------------------------------------------------------
rem Kill whatever holds 8787/8788/3000, except Docker Desktop's own child
rem processes (killing those takes the whole engine down).
rem
rem Turbopack also spawns worker processes that hold no listening port, so the
rem port scan below cannot see them. Left behind they pile up (28 processes /
rem ~2.7 GB observed) until the dev server stops answering. They are swept by
rem command line first.
rem ---------------------------------------------------------------------------
:free_ports
powershell -NoProfile -ExecutionPolicy Bypass -Command "$w=Get-CimInstance Win32_Process | Where-Object { $_.Name -eq 'node.exe' -and $_.CommandLine -like '*pojun*web*' -and $_.CommandLine -notlike '*context7*' }; if($w){ Write-Host ('[Pojun] sweeping '+@($w).Count+' frontend process(es)'); foreach($x in $w){ Stop-Process -Id $x.ProcessId -Force -ErrorAction SilentlyContinue } }"
powershell -NoProfile -ExecutionPolicy Bypass -Command "$skip='com.docker','docker','wslrelay','vpnkit','wslhost','docker-proxy'; foreach($p in 8787,8788,3000){ $c=Get-NetTCPConnection -LocalPort $p -State Listen -ErrorAction SilentlyContinue; if($c){ foreach($x in $c){ $op=$x.OwningProcess; $pr=(Get-Process -Id $op -ErrorAction SilentlyContinue); $nm=if($pr){$pr.ProcessName}else{''}; $isDocker=$false; foreach($s in $skip){ if($nm -like ('*'+$s+'*')){ $isDocker=$true } }; if($isDocker){ Write-Host ('[Pojun] Port '+$p+' held by Docker process '+$nm+' (pid='+$op+') - skipped') } else { Write-Host ('[Pojun] Freeing port '+$p+' from '+$nm+' (pid='+$op+')'); Stop-Process -Id $op -Force -ErrorAction SilentlyContinue } } } }"
exit /b 0

rem ---------------------------------------------------------------------------
rem Poll /api/health until it answers 200 (about 80 seconds).
rem ---------------------------------------------------------------------------
:wait_health
for /l %%i in (1,1,40) do (
	powershell -NoProfile -ExecutionPolicy Bypass -Command "try { $r=Invoke-WebRequest -UseBasicParsing -Uri '%HEALTH_URL%' -TimeoutSec 2; if($r.StatusCode -eq 200){exit 0} } catch {}; exit 1" >nul 2>&1
	if not errorlevel 1 exit /b 0
	ping -n 3 127.0.0.1 >nul
)
exit /b 1
