@echo off
REM Copyright (c) 2025 Smart Site Team
REM SPDX-License-Identifier: Apache-2.0
REM https://smartsite.top/
REM Contact: zkxxa@qq.com, zcwebms@gmail.com
REM
REM Smart Site - ss-rtdb dual remote push (GitHub + Gitee mirror).
REM
REM Usage:
REM   bin\push-remote.bat                  push the current branch to both remotes
REM   bin\push-remote.bat main             push a specific local branch
REM   bin\push-remote.bat main master      override the Gitee branch name
REM
REM Thin wrapper: the guards, the push order and the GitHub-unreachable hint live in
REM bin\lib\push.bat, which is shared with the other release scripts. See that file for
REM the full strategy description (GitHub first, Gitee always attempted, main -> master,
REM and the >50MB outgoing-pack guard).
REM ============================================================

call "%~dp0lib\push.bat" %*
exit /b %ERRORLEVEL%
