@echo off
rem Uninstall.bat - undo Install.bat: removes the shortcuts and the achievement blocker (if it was installed),
rem restoring the game's original steam_api64.dll. This folder is left alone; delete it yourself.
cd /d "%~dp0"
if not exist reverse-offline.exe (
    echo reverse-offline.exe is not in this folder.
    echo.
    pause
    exit /b 1
)
"%~dp0reverse-offline.exe" uninstall %*
echo.
pause
