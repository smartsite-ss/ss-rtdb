@echo off
REM Copyright (c) 2025 Smart Site Team
REM SPDX-License-Identifier: Apache-2.0
REM https://smartsite.top/
REM Contact: zkxxa@qq.com, zcwebms@gmail.com
REM
REM ============================================================
REM  ss-rtdb - shared environment checks (used by every bin\ script)
REM
REM  Usage:
REM    call "%~dp0lib\check-env.bat" node
REM    call "%~dp0lib\check-env.bat" go
REM    call "%~dp0lib\check-env.bat" git
REM    call "%~dp0lib\check-env.bat" scp
REM    call "%~dp0lib\check-env.bat" ssh
REM
REM  Success: prints nothing, returns 0.
REM  Failure: prints one [ERROR] line and returns 1.
REM  The script never calls setlocal, so NODE_MAJOR stays visible to the caller.
REM ============================================================

set "CHECK=%~1"
if /i "%CHECK%"=="node" goto :node
if /i "%CHECK%"=="go" goto :go
if /i "%CHECK%"=="git" goto :git
if /i "%CHECK%"=="scp" goto :scp
if /i "%CHECK%"=="ssh" goto :ssh

echo [ERROR] unknown environment check: %CHECK% (expected node, go, git, scp or ssh).
exit /b 2

:node
where node >nul 2>nul
if errorlevel 1 (
    echo [ERROR] node not found in PATH. ss-rtdb requires Node.js 24 or newer.
    exit /b 1
)
set "NODE_MAJOR="
for /f "delims=" %%v in ('node -p "process.versions.node.split('.')[0]" 2^>nul') do set "NODE_MAJOR=%%v"
if "%NODE_MAJOR%"=="" (
    echo [ERROR] Node.js was found but its version could not be detected.
    exit /b 1
)
if %NODE_MAJOR% LSS 24 (
    echo [ERROR] Node.js %NODE_MAJOR% detected. ss-rtdb requires Node.js 24 or newer.
    exit /b 1
)
exit /b 0

:go
where go >nul 2>nul
if errorlevel 1 (
    echo [ERROR] go not found in PATH. A Go toolchain is required for the Go backend.
    exit /b 1
)
exit /b 0

:git
where git >nul 2>nul
if errorlevel 1 (
    echo [ERROR] git not found in PATH.
    exit /b 1
)
git rev-parse --git-dir >nul 2>&1
if errorlevel 1 (
    echo [ERROR] the current directory is not a git working tree.
    exit /b 1
)
exit /b 0

:scp
where scp >nul 2>nul
if errorlevel 1 (
    echo [ERROR] scp not found in PATH. Install the OpenSSH client to upload packages.
    exit /b 1
)
exit /b 0

:ssh
where ssh >nul 2>nul
if errorlevel 1 (
    echo [ERROR] ssh not found in PATH. Install the OpenSSH client to run remote commands.
    exit /b 1
)
exit /b 0
