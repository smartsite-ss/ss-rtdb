@echo off
REM Copyright (c) 2025 Smart Site Team
REM SPDX-License-Identifier: Apache-2.0
REM https://smartsite.top/
REM Contact: zkxxa@qq.com, zcwebms@gmail.com
REM
REM ============================================================
REM  ss-rtdb - upload a package file or directory over SCP (shared sub-script)
REM
REM  Called by bin\upload-rtdb.bat; can also be used directly:
REM    call "bin\lib\upload.bat" <file-or-dir> <host> <user> <dest-dir> [port] [identity-file]
REM
REM  Examples:
REM    call "bin\lib\upload.bat" release\publish\ss-rtdb-v0.2.0-win-amd64.zip 10.0.0.5 deploy /opt/ss-rtdb
REM    call "bin\lib\upload.bat" release\publish\ss-rtdb-v0.2.0-linux-amd64 10.0.0.5 root /opt/ss-rtdb 2222 C:\Users\me\.ssh\id_ed25519
REM
REM  Exit codes: 0 = uploaded, 1 = usage error or scp failure.
REM ============================================================

setlocal

set "SRC=%~1"
set "HOST=%~2"
set "REMOTE_USER=%~3"
set "DEST=%~4"
set "SSH_PORT=%~5"
set "IDENTITY=%~6"

if "%SRC%"=="" goto :usage
if "%HOST%"=="" goto :usage
if "%REMOTE_USER%"=="" goto :usage
if "%DEST%"=="" goto :usage
if not exist "%SRC%" (
    echo [ERROR] upload source not found: %SRC%
    exit /b 1
)
if "%SSH_PORT%"=="" set "SSH_PORT=22"

call "%~dp0check-env.bat" scp
if errorlevel 1 exit /b 1

set "KEY_ARG="
if not "%IDENTITY%"=="" set "KEY_ARG=-i "%~6""
set "MODE_ARG="
if exist "%SRC%\" set "MODE_ARG=-r"

echo [INFO] uploading %SRC% -^> %REMOTE_USER%@%HOST%:%DEST% ^(port %SSH_PORT%^)
scp %KEY_ARG% -P %SSH_PORT% %MODE_ARG% "%SRC%" %REMOTE_USER%@%HOST%:%DEST%
if errorlevel 1 (
    echo [ERROR] scp failed. Check the host, credentials and that %DEST% exists on the server.
    exit /b 1
)
echo [ OK ] upload finished.
exit /b 0

:usage
echo [ERROR] usage: call "%~dp0upload.bat" ^<file-or-dir^> ^<host^> ^<user^> ^<dest-dir^> [port] [identity-file]
exit /b 1
