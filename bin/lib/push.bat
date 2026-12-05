@echo off
REM Copyright (c) 2025 Smart Site Team
REM SPDX-License-Identifier: Apache-2.0
REM https://smartsite.top/
REM Contact: zkxxa@qq.com, zcwebms@gmail.com
REM
REM ============================================================
REM  ss-rtdb - dual remote push (shared sub-script)
REM
REM  Called by bin\push-remote.bat; can also be used directly:
REM    call "bin\lib\push.bat"                push the current branch to both remotes
REM    call "bin\lib\push.bat" main           push a specific local branch
REM    call "bin\lib\push.bat" main master    override the Gitee branch name
REM
REM  Strategy (same as ss-scada/bin/push-remote.bat):
REM    1. GitHub (origin) is the source of truth - push it FIRST.
REM    2. Gitee (gitee) is a mirror - ALWAYS attempted, even when GitHub fails.
REM       GitHub is often unreachable from CN networks (443 reset/timeout);
REM       skipping Gitee would leave BOTH remotes stale.
REM    3. Branch mapping: main goes to master on Gitee (AGENTS.md section 9);
REM       any other branch keeps its own name unless arg2 overrides it.
REM    4. Large-binary guard: never commit runtime data or build output
REM       (rtdb-data/, release/, dist/, bin\.sea-tools/).
REM
REM  Exit codes: 0 = both remotes synced, 1 = at least one remote failed.
REM  Sets GH_OK / GE_OK to 1 when the corresponding push succeeded.
REM ============================================================

REM Resolve the repository root (bin\lib\..\..) so the script works from any cwd.
set "ROOT=%~dp0..\.."
cd /d "%ROOT%" || (echo [FAIL] Cannot resolve the repository root. & exit /b 1)
if not exist "%ROOT%\.git" (
    echo [FAIL] %ROOT% is not a git working tree.
    exit /b 1
)

REM Branch from arg1, fallback to the current checked-out branch.
set "BRANCH=%~1"
if "%BRANCH%"=="" (
    for /f "delims=" %%B in ('git rev-parse --abbrev-ref HEAD') do set "BRANCH=%%B"
)

REM Gitee branch from arg2, fallback to main -> master (everything else keeps its name).
set "GITEE_BRANCH=%~2"
if "%GITEE_BRANCH%"=="" (
    if /i "%BRANCH%"=="main" (set "GITEE_BRANCH=master") else (set "GITEE_BRANCH=%BRANCH%")
)

echo ============================================================
echo  ss-rtdb - Dual Remote Push
echo  Repo   : %cd%
echo  Branch : %BRANCH%  -^>  gitee/%GITEE_BRANCH%
echo ============================================================

REM Guard: both remotes must be configured.
git remote get-url origin >nul 2>&1
if errorlevel 1 (
    echo [FAIL] Remote "origin" ^(GitHub^) is not configured.
    exit /b 1
)
git remote get-url gitee >nul 2>&1
if errorlevel 1 (
    echo [FAIL] Remote "gitee" is not configured.
    exit /b 1
)

REM Guard: branch must exist locally.
git rev-parse --verify --quiet "%BRANCH%" >nul 2>&1
if errorlevel 1 (
    echo [FAIL] Branch "%BRANCH%" does not exist locally.
    exit /b 1
)

REM Guard: refuse to push a detached HEAD.
if "%BRANCH%"=="HEAD" (
    echo [FAIL] Detached HEAD state - checkout a branch first.
    exit /b 1
)

REM Guard: refuse to push when the outgoing pack is huge (^>50MB).
REM Almost always means runtime data or release output was committed by mistake.
set "OUT_SIZE=0"
for /f "delims=" %%S in ('git rev-list --objects %BRANCH% --not --remotes^=origin 2^>nul ^| git cat-file --batch-check^="%%(objecttype) %%^(objectsize%%) %%^(objectname%%)" 2^>nul ^| findstr /b "blob " ') do (
    for /f "tokens=2" %%Z in ("%%S") do set /a OUT_SIZE+=%%Z/1024 2>nul
)
if %OUT_SIZE% GTR 51200 (
    echo [FAIL] Outgoing blobs total about %OUT_SIZE% KB ^(^>50MB^).
    echo        Large binaries detected - remove them from the commits
    echo        ^(gitignore + git reset --soft^) before pushing.
    exit /b 1
)

for /f "delims=" %%C in ('git rev-parse --short HEAD') do set "LOCAL_HEAD=%%C"
echo  Local  : %LOCAL_HEAD% (%BRANCH%)
echo.

set "GH_OK=0"
set "GE_OK=0"

echo [1/2] Pushing to GitHub (origin / source of truth) ...
git push origin %BRANCH%
if errorlevel 1 (
    echo.
    echo [WARN] GitHub push FAILED ^(network/443^). Continuing with Gitee.
    echo        If github.com resolves to an unreachable address, retry with:
    echo          git -c "http.curloptResolve=github.com:443:140.82.113.4" push origin %BRANCH%
) else (
    set "GH_OK=1"
    echo [ OK ] GitHub updated.
)

echo.
echo [2/2] Pushing to Gitee (gitee / mirror, branch %GITEE_BRANCH%) ...
git push gitee %BRANCH%:%GITEE_BRANCH%
if errorlevel 1 (
    echo [FAIL] Gitee push FAILED. Retry later with: git push gitee %BRANCH%:%GITEE_BRANCH%
) else (
    set "GE_OK=1"
    echo [ OK ] Gitee updated.
)

echo.
echo ============================================================
if "%GH_OK%"=="1" if "%GE_OK%"=="1" (
    echo  [DONE] Both remotes synced.
) else if "%GE_OK%"=="1" (
    echo  [PARTIAL] Gitee synced. GitHub unreachable - retry later:
    echo            git push origin %BRANCH%
) else if "%GH_OK%"=="1" (
    echo  [PARTIAL] GitHub synced. Gitee failed - retry later:
    echo            git push gitee %BRANCH%:%GITEE_BRANCH%
) else (
    echo  [FAIL] Both remotes unreachable. Check network/proxy.
)
echo  Branch : %BRANCH%  Commit: %LOCAL_HEAD%
echo  GitHub : origin/%BRANCH%
echo  Gitee  : gitee/%GITEE_BRANCH%
echo ============================================================
if "%GH_OK%"=="0" if "%GE_OK%"=="0" exit /b 1
exit /b 0
