@echo off
setlocal
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0scripts\install.ps1" -InstallDocker %*
set "result=%errorlevel%"
if not "%result%"=="0" echo Installation stopped. Check the message above.
pause
exit /b %result%
