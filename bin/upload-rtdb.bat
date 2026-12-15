@echo off
REM Copyright (c) 2025 Smart Site Team
REM SPDX-License-Identifier: Apache-2.0
REM https://smartsite.top/
REM Contact: zkxxa@qq.com, zcwebms@gmail.com
REM
REM ============================================================
REM  ss-rtdb - build a release package and upload it to a server
REM
REM  Pipeline:
REM    1. bin\publish-rtdb.bat  builds the package, the zip and the sha256 file
REM       (see that script for the package layout and the backend options).
REM    2. bin\lib\upload.bat    copies <package>.zip and <package>.zip.sha256 over SCP.
REM    3. --restart             optionally runs RTDB_DEPLOY_RESTART_CMD over SSH.
REM
REM  Usage:
REM    bin\upload-rtdb.bat --host=<host> --user=<user> --dest=<remote-dir> --tag=vX.Y.Z [options]
REM
REM  Required:
REM    --host=<host>        server address (IP or host name)
REM    --user=<user>        SSH user on the server
REM    --dest=<dir>         existing remote directory that receives the zip
REM    --tag=vX.Y.Z         release tag; also decides the package directory name
REM
REM  Optional:
REM    --port=<n>           SSH port (default 22)
REM    --key=<file>         SSH identity file
REM    --backend=node|go|node,go   default: node (forwarded to publish-rtdb.bat)
REM    --target-os=win|linux       default: win
REM    --arch=amd64|arm64          default: amd64
REM    --no-build                  reuse the existing dist folders
REM    --no-web                    skip the web console bundle
REM    --restart                   install the package on the server afterwards (see below)
REM    --install-root=<dir>        server install root for the built-in installer
REM                                (default: /home/ss-rtdb)
REM    --help                      show this text
REM
REM  --restart runs one of two modes:
REM    1. built-in installer (default): copies bin\lib\remote-install.sh next to the
REM       archive and runs it over SSH. The installer stops the service, unpacks the
REM       package into <install-root>/releases/<version>, syncs <install-root>/admin/dist,
REM       flips the <install-root>/current symlink, starts the service and verifies that
REM       /api/v1/status reports the new version. Re-uploading the same tag overwrites the
REM       previous install in place, and a failed version check rolls back to the release
REM       that was active before.
REM    2. custom command: when RTDB_DEPLOY_RESTART_CMD is set it runs instead of the
REM       installer, for servers that do not use the releases/current layout.
REM
REM  Environment fallbacks: RTDB_DEPLOY_HOST, RTDB_DEPLOY_USER, RTDB_DEPLOY_DEST,
REM  RTDB_DEPLOY_PORT, RTDB_DEPLOY_KEY, RTDB_DEPLOY_RESTART_CMD,
REM  RTDB_DEPLOY_INSTALL_ROOT.
REM
REM  Private fallback: release/private/deploy.conf.json (gitignored) supplies
REM  server.host/port/username, deploy.remoteRoot/installRoot and release.tag/backend/targetOs/arch.
REM  server.password is read by bin\lib\ssh-askpass.bat when no --key is given.
REM
REM  Examples:
REM    bin\upload-rtdb.bat --host=10.0.0.5 --user=deploy --dest=/opt/ss-rtdb --tag=v0.2.0
REM    bin\upload-rtdb.bat --host=10.0.0.5 --user=root --dest=/opt/ss-rtdb --tag=v0.2.0 ^
REM                        --backend=go --target-os=linux --arch=arm64 --restart
REM    bin\upload-rtdb.bat --host=smartsite.top --user=root --dest=/home/ss-rtdb/incoming  --tag=v0.2.3-node --backend=node --target-os=linux --arch=amd64
REM    bin\upload-rtdb.bat --host=smartsite.top --user=root --dest=/home/ss-rtdb/incoming  --tag=v0.2.3-go --backend=go --target-os=linux --arch=amd64
REM    upload-rtdb.bat --host=117.72.244.100 --user=root --dest=/home/ss-rtdb/incoming --tag=v0.2.6-go --backend=go --target-os=linux --arch=amd64 --restart

REM ============================================================

setlocal enabledelayedexpansion

set "ROOT=%~dp0.."
cd /d "%ROOT%"
set "U_HOST=%RTDB_DEPLOY_HOST%"
set "U_USER=%RTDB_DEPLOY_USER%"
set "U_DEST=%RTDB_DEPLOY_DEST%"
set "U_PORT=%RTDB_DEPLOY_PORT%"
set "U_KEY=%RTDB_DEPLOY_KEY%"
set "U_TAG="
set "U_BACKEND=node"
set "U_OS=win"
set "U_ARCH=amd64"
set "U_NO_BUILD=0"
set "U_NO_WEB=0"
set "U_RESTART=0"
set "U_RESTART_CMD=%RTDB_DEPLOY_RESTART_CMD%"
set "U_ROOT=%RTDB_DEPLOY_INSTALL_ROOT%"
set "U_HELP=0"
set "U_ARGS=%*"

REM ------------------------------------------------------------------ private config fallback
REM  The private file is gitignored (release/private/) and mirrors the ss-v7 deploy.conf.json shape.
set "U_PRIVATE_CONFIG=%ROOT%\release\private\deploy.conf.json"
if not exist "%U_PRIVATE_CONFIG%" goto :private_config_done
for %%F in ("%U_PRIVATE_CONFIG%") do set "U_PRIVATE_CONFIG=%%~fF"
if "!U_HOST!"=="" for /f "usebackq delims=" %%v in (`powershell -NoProfile -ExecutionPolicy Bypass -Command "$j=Get-Content -LiteralPath '%U_PRIVATE_CONFIG%' -Raw -Encoding UTF8 | ConvertFrom-Json; $j.server.host"`) do set "U_HOST=%%v"
if "!U_USER!"=="" for /f "usebackq delims=" %%v in (`powershell -NoProfile -ExecutionPolicy Bypass -Command "$j=Get-Content -LiteralPath '%U_PRIVATE_CONFIG%' -Raw -Encoding UTF8 | ConvertFrom-Json; $j.server.username"`) do set "U_USER=%%v"
if "!U_PORT!"=="" for /f "usebackq delims=" %%v in (`powershell -NoProfile -ExecutionPolicy Bypass -Command "$j=Get-Content -LiteralPath '%U_PRIVATE_CONFIG%' -Raw -Encoding UTF8 | ConvertFrom-Json; $j.server.port"`) do set "U_PORT=%%v"
if "!U_DEST!"=="" for /f "usebackq delims=" %%v in (`powershell -NoProfile -ExecutionPolicy Bypass -Command "$j=Get-Content -LiteralPath '%U_PRIVATE_CONFIG%' -Raw -Encoding UTF8 | ConvertFrom-Json; $j.deploy.remoteRoot"`) do set "U_DEST=%%v"
if "!U_ROOT!"=="" for /f "usebackq delims=" %%v in (`powershell -NoProfile -ExecutionPolicy Bypass -Command "$j=Get-Content -LiteralPath '%U_PRIVATE_CONFIG%' -Raw -Encoding UTF8 | ConvertFrom-Json; $j.deploy.installRoot"`) do set "U_ROOT=%%v"
if "!U_TAG!"=="" for /f "usebackq delims=" %%v in (`powershell -NoProfile -ExecutionPolicy Bypass -Command "$j=Get-Content -LiteralPath '%U_PRIVATE_CONFIG%' -Raw -Encoding UTF8 | ConvertFrom-Json; $j.release.tag"`) do set "U_TAG=%%v"
if "!U_BACKEND!"=="node" for /f "usebackq delims=" %%v in (`powershell -NoProfile -ExecutionPolicy Bypass -Command "$j=Get-Content -LiteralPath '%U_PRIVATE_CONFIG%' -Raw -Encoding UTF8 | ConvertFrom-Json; $j.release.backend"`) do if not "%%v"=="" set "U_BACKEND=%%v"
if "!U_OS!"=="win" for /f "usebackq delims=" %%v in (`powershell -NoProfile -ExecutionPolicy Bypass -Command "$j=Get-Content -LiteralPath '%U_PRIVATE_CONFIG%' -Raw -Encoding UTF8 | ConvertFrom-Json; $j.release.targetOs"`) do if not "%%v"=="" set "U_OS=%%v"
if "!U_ARCH!"=="amd64" for /f "usebackq delims=" %%v in (`powershell -NoProfile -ExecutionPolicy Bypass -Command "$j=Get-Content -LiteralPath '%U_PRIVATE_CONFIG%' -Raw -Encoding UTF8 | ConvertFrom-Json; $j.release.arch"`) do if not "%%v"=="" set "U_ARCH=%%v"
:private_config_done

:parse_args
if "!U_ARGS!"=="" goto :args_done
set "U_ARG="
set "U_REST="
for /f "tokens=1* delims= " %%A in ("!U_ARGS!") do (
    set "U_ARG=%%A"
    set "U_REST=%%B"
)
if /i "!U_ARG!"=="--help" set "U_HELP=1"
if /i "!U_ARG!"=="-h" set "U_HELP=1"
if /i "!U_ARG!"=="--no-build" set "U_NO_BUILD=1"
if /i "!U_ARG!"=="--no-web" set "U_NO_WEB=1"
if /i "!U_ARG!"=="--restart" set "U_RESTART=1"
if /i "!U_ARG:~0,7!"=="--host=" set "U_HOST=!U_ARG:~7!"
if /i "!U_ARG:~0,7!"=="--user=" set "U_USER=!U_ARG:~7!"
if /i "!U_ARG:~0,7!"=="--dest=" set "U_DEST=!U_ARG:~7!"
if /i "!U_ARG:~0,7!"=="--port=" set "U_PORT=!U_ARG:~7!"
if /i "!U_ARG:~0,6!"=="--key=" set "U_KEY=!U_ARG:~6!"
if /i "!U_ARG:~0,6!"=="--tag=" set "U_TAG=!U_ARG:~6!"
if /i "!U_ARG:~0,10!"=="--backend=" set "U_BACKEND=!U_ARG:~10!"
if /i "!U_ARG:~0,12!"=="--target-os=" set "U_OS=!U_ARG:~12!"
if /i "!U_ARG:~0,7!"=="--arch=" set "U_ARCH=!U_ARG:~7!"
if /i "!U_ARG:~0,15!"=="--install-root=" set "U_ROOT=!U_ARG:~15!"
set "U_ARGS=!U_REST!"
goto :parse_args
:args_done

if "!U_HELP!"=="1" (
    echo Usage: bin\upload-rtdb.bat --host=^<host^> --user=^<user^> --dest=^<remote-dir^> --tag=vX.Y.Z [options]
    echo   --port=N  --key=^<file^>  --backend=node^|go^|node,go  --target-os=win^|linux
    echo   --arch=amd64^|arm64  --no-build  --no-web  --restart  --install-root=^<dir^>
    echo See the header of this script for the full option list and the environment fallbacks.
    exit /b 0
)

if "!U_HOST!"=="" goto :usage
if "!U_USER!"=="" goto :usage
if "!U_DEST!"=="" goto :usage
if "!U_TAG!"=="" goto :usage
if "!U_PORT!"=="" set "U_PORT=22"
if "!U_ROOT!"=="" set "U_ROOT=/home/ss-rtdb"

REM  Use the private config password through OpenSSH askpass when no identity file was supplied.
if exist "%U_PRIVATE_CONFIG%" if "!U_KEY!"=="" (
    set "SSH_ASKPASS=%~dp0lib\ssh-askpass.bat"
    set "SSH_ASKPASS_REQUIRE=force"
    set "DISPLAY=:0"
)

call "%~dp0lib\check-env.bat" node
if errorlevel 1 exit /b 1
if /i "!U_BACKEND!"=="go" call "%~dp0lib\check-env.bat" go
if errorlevel 1 exit /b 1

set "PUB_ARGS=--tag=!U_TAG! --backend=!U_BACKEND! --target-os=!U_OS! --arch=!U_ARCH! --zip --clean"
if "!U_NO_BUILD!"=="1" set "PUB_ARGS=!PUB_ARGS! --no-build"
if "!U_NO_WEB!"=="1" set "PUB_ARGS=!PUB_ARGS! --no-web"

echo ============================================================
echo  ss-rtdb - Build and Upload
echo  Tag    : !U_TAG!
echo  Target : !U_USER!@!U_HOST!:!U_DEST! ^(port !U_PORT!^)
echo ============================================================
echo.
echo [1/3] building the release package ...
call "%~dp0publish-rtdb.bat" !PUB_ARGS!
if errorlevel 1 (
    echo [ERROR] packaging failed - nothing was uploaded.
    exit /b 1
)

for %%P in ("%ROOT%\release\publish\ss-rtdb-!U_TAG!-!U_OS!-!U_ARCH!.zip") do set "ZIP_PATH=%%~fP"
if not exist "!ZIP_PATH!" (
    echo [ERROR] package archive not found: !ZIP_PATH!
    exit /b 1
)

echo.
echo [2/3] uploading the archive ...
call "%~dp0lib\upload.bat" "!ZIP_PATH!" "!U_HOST!" "!U_USER!" "!U_DEST!" "!U_PORT!" "!U_KEY!"
if errorlevel 1 exit /b 1
call "%~dp0lib\upload.bat" "!ZIP_PATH!.sha256" "!U_HOST!" "!U_USER!" "!U_DEST!" "!U_PORT!" "!U_KEY!"
if errorlevel 1 exit /b 1

if not "!U_RESTART!"=="1" (
    echo.
    echo [3/3] skipping the server update ^(pass --restart to install^).
    goto :done
)

echo.
echo [3/3] installing the package on the server ...
call "%~dp0lib\check-env.bat" ssh
if errorlevel 1 exit /b 1
set "SSH_ARGS=-p !U_PORT!"
if not "!U_KEY!"=="" set "SSH_ARGS=-i "!U_KEY!" !SSH_ARGS!"

if not "!U_RESTART_CMD!"=="" (
    echo   mode: custom RTDB_DEPLOY_RESTART_CMD
    ssh !SSH_ARGS! !U_USER!@!U_HOST! "!U_RESTART_CMD!"
    if errorlevel 1 (
        echo [ERROR] the remote restart command failed.
        exit /b 1
    )
    echo [ OK ] remote restart finished.
    goto :done
)

echo   mode: built-in installer ^(install root !U_ROOT!^)
echo   - stops the service and replaces !U_ROOT!/releases/^<version^> ^(from VERSION.json^)
echo   - syncs !U_ROOT!/admin/dist, flips current, restarts and verifies the version
call "%~dp0lib\upload.bat" "%~dp0lib\remote-install.sh" "!U_HOST!" "!U_USER!" "!U_DEST!" "!U_PORT!" "!U_KEY!"
if errorlevel 1 exit /b 1
ssh !SSH_ARGS! !U_USER!@!U_HOST! "sh '!U_DEST!/remote-install.sh' '!U_DEST!/ss-rtdb-!U_TAG!-!U_OS!-!U_ARCH!.zip' '!U_ROOT!'"
if errorlevel 1 (
    echo [ERROR] the server installer failed - see its output above.
    exit /b 1
)

:done

echo.
echo ============================================================
echo  [DONE] uploaded ss-rtdb !U_TAG! to !U_HOST!:!U_DEST!
echo ============================================================
exit /b 0

:usage
echo [ERROR] missing required options. Usage:
echo   bin\upload-rtdb.bat --host=^<host^> --user=^<user^> --dest=^<remote-dir^> --tag=vX.Y.Z
echo See bin\upload-rtdb.bat --help for the optional flags.
exit /b 1
