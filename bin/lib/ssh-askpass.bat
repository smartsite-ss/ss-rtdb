@echo off
REM Copyright (c) 2025 Smart Site Team
REM SPDX-License-Identifier: Apache-2.0
REM https://smartsite.top/
REM Contact: zkxxa@qq.com, zcwebms@gmail.com
REM
REM OpenSSH askpass helper for the private deploy config.
REM The password is read at runtime and never stored in this script.
setlocal
set "CONFIG=%~dp0..\..\release\private\deploy.conf.json"
if not exist "%CONFIG%" exit /b 1
powershell -NoProfile -ExecutionPolicy Bypass -Command "$j = Get-Content -LiteralPath '%CONFIG%' -Raw -Encoding UTF8 | ConvertFrom-Json; [Console]::Out.WriteLine($j.server.password)"
if errorlevel 1 exit /b 1
endlocal
exit /b 0
