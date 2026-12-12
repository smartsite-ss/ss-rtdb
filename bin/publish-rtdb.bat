@echo off
REM Copyright (c) 2025 Smart Site Team
REM SPDX-License-Identifier: Apache-2.0
REM https://smartsite.top/
REM Contact: zkxxa@qq.com, zcwebms@gmail.com
REM
REM ./publish-rtdb.bat --tag=v0.2.0 --backend=go --target-os=win  --zip
REM ============================================================
REM  ss-rtdb - Package Publisher (modeled after ss-v7 publish-smart-site.bat)
REM
REM  Assemble one self-contained package per target OS and backend:
REM      release\ss-win\04-win-node     (Node backend, rtdb-node sources, needs Node >= 24)
REM      release\ss-win\06-win-go       (Go backend, single rtdbctl binary)
REM      release\ss-linux\04-linux-node
REM      release\ss-linux\06-linux-go
REM
REM  Package layout (identical for every backend):
REM      backends\node\rtdb-node\...    Node workspace sources (zero runtime deps)
REM      backends\go\rtdbctl(.exe)      Go CLI + server (serve)
REM      admin\dist\                    Web console (served at /admin/, both backends)
REM      conf\rtdb-server.json          Packaged default config (admin.staticDir=./admin/dist)
REM      bin\start-node.bat|sh          Start the Node backend
REM      bin\start-go.bat|sh            Start the Go backend (rtdbctl serve)
REM      start.bat / start.sh           Start the ACTIVE backend (first of --backend)
REM      bin\rtdbctl-node.bat|sh        rtdbctl via Node
REM      bin\rtdbctl-go.bat|sh          rtdbctl via the Go binary
REM      bin\stop.bat|sh  status.bat    Stop by port / show status
REM      VERSION.json  README.md  LICENSE
REM
REM  Usage:
REM    publish-rtdb.bat [options]
REM
REM  Examples (most common invocations):
REM    publish-rtdb.bat
REM        Node backend, Windows amd64 -> release\ss-win\04-win-node
REM    publish-rtdb.bat --backend=node,go --clean
REM        Both backends in one Windows package (the Go binary is compiled here)
REM    publish-rtdb.bat --backend=go --target-os=linux --arch=arm64
REM        Self-contained Linux arm64 package (cross-compiled, CGO disabled)
REM    publish-rtdb.bat --tag=v0.2.0 --zip
REM        Versioned Windows Node release under release\publish\, with zip + sha256
REM    publish-rtdb.bat --tag=v0.2.0 --backend=go --target-os=linux --zip
REM        Versioned Linux Go release, ready for bin\upload-rtdb.bat
REM    publish-rtdb.bat --no-build
REM        Reuse the existing dist folders (skips npm builds; the Go binary is
REM        still compiled when --backend includes go)
REM    publish-rtdb.bat --target=D:\pkg\rtdb --port=6190
REM        Custom output directory plus a patched listen port
REM    publish-rtdb.bat --help
REM        Print the short option summary
REM
REM  Backend selection (the FIRST entry is the active backend used by start.bat):
REM    --backend=node          Node backend only (DEFAULT)
REM    --backend=go            Go backend only
REM    --backend=node,go       Ship both into ONE package
REM
REM  Platform:
REM    --target-os=win|linux   Default: win (cross-compile the Go binary with GOOS)
REM    --arch=amd64|arm64      Default: amd64 (GOARCH for the Go backend)
REM    --target=<dir>          Explicit output directory (overrides every default)
REM
REM  Build / packaging behavior:
REM    --no-build              Reuse existing dist (skips npm builds; the Go binary is
REM                            always compiled because go build IS the packaging step)
REM    --no-web                Skip the web console build and admin\dist copy
REM    --port=6180             Patch the packaged conf port (default: keep conf value)
REM    --clean                 Wipe the target directory first
REM    --zip                   Produce <target>.zip next to the target directory
REM
REM  Versioned release:
REM    --tag=v0.2.0 [--backend=go] [--target-os=linux]
REM                            Output to release\publish\ss-rtdb-<tag>-<os>-<arch>\
REM                            plus zip + sha256 + VERSION.json (implies --zip).
REM
REM  Package defaults: the packaged conf bootstraps the administrator as admin / admin
REM  (auth.bootstrapUsername / auth.bootstrapPassword). The bootstrap only runs when the
REM  target data root has no user store yet, so an existing deployment keeps its accounts.
REM
REM  Requirements on the BUILD machine: Node.js >= 24 (assembly + web build) and, for
REM  --backend=go, a Go toolchain. The NODE package needs Node >= 24 on the TARGET machine;
REM  the GO package is self-contained (single binary, no runtime deps).
REM ============================================================

setlocal enabledelayedexpansion

set "ROOT=%~dp0.."
cd /d "%ROOT%"

REM ------------------------------------------------------------------ parse arguments
set "PKG_BACKENDS=node"
set "PKG_OS=win"
set "PKG_ARCH=amd64"
set "PKG_TARGET="
set "PKG_TAG="
set "PKG_NO_BUILD=0"
set "PKG_NO_WEB=0"
set "PKG_CLEAN=0"
set "PKG_ZIP=0"
set "PKG_PORT=0"
set "PKG_HELP=0"
set "PKG_ARGS=%*"

:parse_args
if "!PKG_ARGS!"=="" goto :args_done
set "PKG_ARG="
set "PKG_REST="
for /f "tokens=1* delims= " %%A in ("!PKG_ARGS!") do (
    set "PKG_ARG=%%A"
    set "PKG_REST=%%B"
)
if /i "!PKG_ARG!"=="--help" set "PKG_HELP=1"
if /i "!PKG_ARG!"=="-h" set "PKG_HELP=1"
if /i "!PKG_ARG!"=="--no-build" set "PKG_NO_BUILD=1"
if /i "!PKG_ARG!"=="--no-web" set "PKG_NO_WEB=1"
if /i "!PKG_ARG!"=="--clean" set "PKG_CLEAN=1"
if /i "!PKG_ARG!"=="--zip" set "PKG_ZIP=1"
if /i "!PKG_ARG:~0,10!"=="--backend=" set "PKG_BACKENDS=!PKG_ARG:~10!"
if /i "!PKG_ARG:~0,12!"=="--target-os=" set "PKG_OS=!PKG_ARG:~12!"
if /i "!PKG_ARG:~0,7!"=="--arch=" set "PKG_ARCH=!PKG_ARG:~7!"
if /i "!PKG_ARG:~0,9!"=="--target=" set "PKG_TARGET=!PKG_ARG:~9!"
if /i "!PKG_ARG:~0,6!"=="--tag=" set "PKG_TAG=!PKG_ARG:~6!"
if /i "!PKG_ARG:~0,10!"=="--version=" set "PKG_TAG=!PKG_ARG:~10!"
if /i "!PKG_ARG:~0,7!"=="--port=" set "PKG_PORT=!PKG_ARG:~7!"
set "PKG_ARGS=!PKG_REST!"
goto :parse_args
:args_done

if "!PKG_HELP!"=="1" (
    echo Usage: bin\publish-rtdb.bat [--backend=node^|go^|node,go] [--target-os=win^|linux]
    echo                            [--arch=amd64^|arm64] [--target=^<dir^>] [--tag=vX.Y.Z]
    echo                            [--no-build] [--no-web] [--port=N] [--clean] [--zip]
    echo See the header of this script for the full option list and the package layout.
    exit /b 0
)

REM ------------------------------------------------------------------ sanity checks
if not exist "%ROOT%\conf\rtdb-server.json" (
    echo [ERROR] conf\rtdb-server.json not found. Run this script from the repository root.
    exit /b 1
)

set "PKG_WANT_NODE=0"
set "PKG_WANT_GO=0"
set "PKG_ACTIVE="
for %%b in (!PKG_BACKENDS!) do (
    if /i "%%b"=="node" set "PKG_WANT_NODE=1"
    if /i "%%b"=="go" set "PKG_WANT_GO=1"
    if "!PKG_ACTIVE!"=="" set "PKG_ACTIVE=%%b"
)
if "!PKG_ACTIVE!"=="" (
    echo [ERROR] --backend must list at least one backend: node, go or node,go.
    exit /b 1
)
if "!PKG_WANT_NODE!"=="0" if "!PKG_WANT_GO!"=="0" (
    echo [ERROR] unsupported backend list: !PKG_BACKENDS! - expected node and/or go.
    exit /b 1
)
if not "!PKG_OS!"=="win" if not "!PKG_OS!"=="linux" (
    echo [ERROR] unsupported --target-os: !PKG_OS! - expected win or linux.
    exit /b 1
)

REM Shared checks live in bin\lib\check-env.bat (also used by upload-rtdb.bat).
call "%~dp0lib\check-env.bat" node
if errorlevel 1 exit /b 1

if "!PKG_WANT_GO!"=="1" (
    call "%~dp0lib\check-env.bat" go
    if errorlevel 1 exit /b 1
    if not exist "%ROOT%\rtdb-go\cmd\rtdbctl\main.go" (
        echo [ERROR] rtdb-go\cmd\rtdbctl\main.go not found.
        exit /b 1
    )
)
if "!PKG_WANT_NODE!"=="1" if not exist "%ROOT%\rtdb-node\packages\server\src\main.ts" (
    echo [ERROR] rtdb-node\packages\server\src\main.ts not found.
    exit /b 1
)

REM ------------------------------------------------------------------ version and target
set "VERSION="
if not "!PKG_TAG!"=="" set "VERSION=!PKG_TAG!"
if "!VERSION!"=="" for /f "usebackq tokens=*" %%v in (`node -p "require('./rtdb-node/package.json').version"`) do set "VERSION=%%v"
if "!VERSION!"=="" set "VERSION=0.0.0"

REM ISO-8601 build time: %DATE% / %TIME% depend on the OS locale and would put localized text into
REM VERSION.json and the Go ldflags, so ask Node for the timestamp instead. It is resolved before the
REM Go build because the binary embeds it (rtdbserver/server.BuildVersion and BuildDate).
set "BUILT_AT="
for /f "usebackq tokens=*" %%t in (`node -p "new Date().toISOString()"`) do set "BUILT_AT=%%t"

set "TARGET=!PKG_TARGET!"
if "!TARGET!"=="" if not "!PKG_TAG!"=="" set "TARGET=%ROOT%\release\publish\ss-rtdb-!PKG_TAG!-!PKG_OS!-!PKG_ARCH!"
if "!TARGET!"=="" (
    if "!PKG_OS!"=="win" (
        if "!PKG_WANT_GO!"=="1" (
            if "!PKG_WANT_NODE!"=="1" (set "TARGET=%ROOT%\release\ss-win\04-win-node-go") else (set "TARGET=%ROOT%\release\ss-win\06-win-go")
        ) else (
            set "TARGET=%ROOT%\release\ss-win\04-win-node"
        )
    ) else (
        if "!PKG_WANT_GO!"=="1" (
            if "!PKG_WANT_NODE!"=="1" (set "TARGET=%ROOT%\release\ss-linux\04-linux-node-go") else (set "TARGET=%ROOT%\release\ss-linux\06-linux-go")
        ) else (
            set "TARGET=%ROOT%\release\ss-linux\04-linux-node"
        )
    )
)
for %%T in ("!TARGET!") do set "TARGET=%%~fT"

echo [INFO] packaging ss-rtdb !VERSION! (backends=!PKG_BACKENDS! active=!PKG_ACTIVE! os=!PKG_OS! arch=!PKG_ARCH!)
echo [INFO] target directory: !TARGET!

if "!PKG_CLEAN!"=="1" if exist "!TARGET!" (
    echo [INFO] --clean: removing the previous package ...
    rmdir /s /q "!TARGET!"
)
if exist "!TARGET!\backends" (
    echo [INFO] removing the previous backend payload ...
    rmdir /s /q "!TARGET!\backends"
)
if exist "!TARGET!\admin" rmdir /s /q "!TARGET!\admin"
if exist "!TARGET!\conf" rmdir /s /q "!TARGET!\conf"
if exist "!TARGET!\bin" rmdir /s /q "!TARGET!\bin"
if not exist "!TARGET!" mkdir "!TARGET!"
if not exist "!TARGET!" (
    echo [ERROR] cannot create !TARGET!.
    exit /b 1
)

REM ------------------------------------------------------------------ build: node
if "!PKG_WANT_NODE!"=="1" if not "!PKG_NO_BUILD!"=="1" (
    if not exist "%ROOT%\rtdb-node\node_modules" (
        echo [INFO] installing rtdb-node workspace dependencies ...
        pushd "%ROOT%\rtdb-node"
        call npm install || (
            echo [ERROR] npm install failed in rtdb-node.
            popd
            exit /b 1
        )
        popd
    )
    echo [INFO] building core and client-node ...
    pushd "%ROOT%\rtdb-node"
    call npm run build || (
        echo [ERROR] npm run build failed in rtdb-node.
        popd
        exit /b 1
    )
    popd
)

if not "!PKG_NO_WEB!"=="1" if not "!PKG_NO_BUILD!"=="1" (
    if not exist "%ROOT%\rtdb-web\node_modules" (
        echo [INFO] installing web console dependencies ...
        pushd "%ROOT%\rtdb-web"
        call npm install || (
            echo [ERROR] npm install failed in rtdb-web.
            popd
            exit /b 1
        )
        popd
    )
    echo [INFO] building the web console ...
    pushd "%ROOT%\rtdb-web"
    call npm run build || (
        echo [ERROR] the web console build failed.
        popd
        exit /b 1
    )
    popd
)

REM ------------------------------------------------------------------ assemble: node backend
REM The repository-level demo\ directory (Node SDK samples, Python SDK, Smart Site simulator) is
REM repo-only and is NOT copied into the package: its relative imports and conf paths assume the
REM source tree. Only rtdb-node (which now contains packages\client-node) is packaged.
if "!PKG_WANT_NODE!"=="1" (
    echo [INFO] copying Node workspace sources ...
    robocopy "%ROOT%\rtdb-node" "!TARGET!\backends\node\rtdb-node" /E /XD node_modules __tests__ coverage bench-out .git /XF *.tsbuildinfo *.log >nul
    if errorlevel 8 (
        echo [ERROR] robocopy failed while copying rtdb-node.
        exit /b 1
    )
)

REM ------------------------------------------------------------------ assemble: go backend
if "!PKG_WANT_GO!"=="1" (
    echo [INFO] building the Go backend - CGO_ENABLED=0 GOOS=!PKG_OS! GOARCH=!PKG_ARCH! ...
    pushd "%ROOT%\rtdb-go"
    set "CGO_ENABLED=0"
    if "!PKG_OS!"=="win" (
        set "GOOS=windows"
    ) else (
        set "GOOS=linux"
    )
    set "GOARCH=!PKG_ARCH!"
    REM Embed the release tag and the build timestamp so `rtdbctl serve` can report them through
    REM GET /api/v1/status (build.backend / build.version / build.builtAt) and GET /health.
    set "GO_LDFLAGS=-s -w -X smartsite.top/ss-rtdb/rtdb-go/rtdbserver/server.BuildVersion=!VERSION! -X smartsite.top/ss-rtdb/rtdb-go/rtdbserver/server.BuildDate=!BUILT_AT!"
    if "!PKG_OS!"=="win" (
        go build -trimpath -ldflags "!GO_LDFLAGS!" -o "!TARGET!\backends\go\rtdbctl.exe" ./cmd/rtdbctl || (
            echo [ERROR] go build failed.
            popd
            exit /b 1
        )
    ) else (
        go build -trimpath -ldflags "!GO_LDFLAGS!" -o "!TARGET!\backends\go\rtdbctl" ./cmd/rtdbctl || (
            echo [ERROR] go build failed.
            popd
            exit /b 1
        )
    )
    set "GO_LDFLAGS="
    set "GOOS="
    set "GOARCH="
    set "CGO_ENABLED="
    popd
    echo [INFO] copying the Go module manifest ...
    copy /y "%ROOT%\rtdb-go\go.mod" "!TARGET!\backends\go\go.mod" >nul
)

REM ------------------------------------------------------------------ assemble: web console + conf
if not "!PKG_NO_WEB!"=="1" (
    if not exist "%ROOT%\rtdb-web\dist\index.html" (
        echo [WARN] rtdb-web\dist\index.html not found; /admin/ will 404 in this package.
    ) else (
        echo [INFO] copying the web console bundle ...
        robocopy "%ROOT%\rtdb-web\dist" "!TARGET!\admin\dist" /E >nul
        if errorlevel 8 (
            echo [ERROR] robocopy failed while copying the web console.
            exit /b 1
        )
    )
)

echo [INFO] copying the default configuration ...
robocopy "%ROOT%\conf" "!TARGET!\conf" /E >nul
if errorlevel 8 (
    echo [ERROR] robocopy failed while copying conf.
    exit /b 1
)

REM ------------------------------------------------------------------ generated files
echo [INFO] generating start / stop / status scripts and VERSION.json ...
REM BUILT_AT was resolved before the build so the Go binary and VERSION.json carry the same timestamp.
node "%~dp0publish-rtdb-gen.mjs" --target "!TARGET!" --backends "!PKG_BACKENDS!" --os "!PKG_OS!" --arch "!PKG_ARCH!" --port "!PKG_PORT!" --version "!VERSION!" --tag "!PKG_TAG!" --built-at "!BUILT_AT!"
if errorlevel 1 (
    echo [ERROR] the generated-file writer failed.
    exit /b 1
)

copy /y "%ROOT%\README.md" "!TARGET!\README.md" >nul
copy /y "%ROOT%\LICENSE" "!TARGET!\LICENSE" >nul

REM ------------------------------------------------------------------ zip + sha256
set "ZIP_FAILED=0"
if "!PKG_ZIP!"=="1" if not "!PKG_TAG!"=="" (
    echo [INFO] creating the zip archive ...
    if exist "!TARGET!.zip" del /f /q "!TARGET!.zip" >nul 2>&1
    REM Use Windows bsdtar (tar.exe) instead of Compress-Archive: Compress-Archive writes
    REM backslash separators into zip entries, which creates invalid paths when extracted on Linux.
    REM The -C form stores relative paths with forward slashes and does not include the target
    REM directory itself. Retry briefly because antivirus scans can lock packaged files.
    set "ZIP_OK=0"
    for /l %%A in (1,1,3) do (
        if "!ZIP_OK!"=="0" (
            tar.exe -a -cf "!TARGET!.zip" -C "!TARGET!" .
            if not errorlevel 1 if exist "!TARGET!.zip" set "ZIP_OK=1"
            if "!ZIP_OK!"=="0" (
                echo [WARN] zip attempt %%A failed - retrying in 3s ...
                ping -n 4 127.0.0.1 >nul
            )
        )
    )
    if "!ZIP_OK!"=="0" (
        echo [ERROR] cannot create !TARGET!.zip - check that tar.exe is available and no file is locked.
        echo         Stop the server that runs this package ^(bin\stop.bat in the target^) and retry.
        set "ZIP_FAILED=1"
    ) else (
        powershell -NoProfile -Command "$ErrorActionPreference='Stop'; $line=(Get-FileHash -Algorithm SHA256 '!TARGET!.zip').Hash.ToLower() + '  ' + (Split-Path -Leaf '!TARGET!.zip'); [IO.File]::WriteAllText('!TARGET!.zip.sha256', $line + [char]10, [Text.UTF8Encoding]::new($false))"
        if errorlevel 1 (
            echo [ERROR] cannot write !TARGET!.zip.sha256.
            set "ZIP_FAILED=1"
        ) else (
            echo [INFO] zip + sha256 written next to the target directory.
        )
    )
)
REM Exit outside the parenthesised block: an `exit /b` nested in the retry block above is not
REM reliably propagated as the process exit code, which would hide the failure from CI callers.
if "!ZIP_FAILED!"=="1" exit /b 1

REM ------------------------------------------------------------------ summary
set "SHOW_PORT=6180"
if not "!PKG_PORT!"=="0" if not "!PKG_PORT!"=="" set "SHOW_PORT=!PKG_PORT!"
echo.
echo ============================================================
echo  Package ready: !TARGET!
if "!PKG_WANT_NODE!"=="1" echo    Node backend : bin\start-node.bat (needs Node ^>= 24 on target)
if "!PKG_WANT_GO!"=="1" echo    Go backend   : bin\start-go.bat (single binary, self-contained)
echo    Active       : !PKG_ACTIVE!
if "!PKG_OS!"=="win" (
    echo    Status       : bin\status.bat
    echo    Stop         : bin\stop.bat
) else (
    echo    Start        : ./start.sh
    echo    Status       : ./bin/status.sh
    echo    Stop         : ./bin/stop.sh
)
echo    Web console  : http://127.0.0.1:!SHOW_PORT!/admin/
echo    Login        : admin / admin ^(bootstrap admin, fresh data root only^)
echo    Data root    : !TARGET!\rtdb-data (created on first start)
if "!PKG_OS!"=="linux" if "!PKG_WANT_GO!"=="1" echo    Note         : after extracting on Linux run chmod +x backends/go/rtdbctl
echo ============================================================
echo.
endlocal
exit /b 0
