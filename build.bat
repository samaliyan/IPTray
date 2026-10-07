@echo off
rem Builds IPTray.exe and IPTray-Setup.exe (needs Go 1.22+ from https://go.dev/dl/)
cd /d "%~dp0"
go build -trimpath -ldflags "-s -w -H windowsgui" -o IPTray.exe . || goto :err
copy /y IPTray.exe setup\IPTray.exe >nul
go build -trimpath -ldflags "-s -w -H windowsgui" -o IPTray-Setup.exe ./setup || goto :err
echo.
echo Done: IPTray.exe (portable) and IPTray-Setup.exe (installer)
pause
exit /b 0
:err
echo.
echo BUILD FAILED
pause
exit /b 1
