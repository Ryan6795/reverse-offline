@echo off
rem Install.bat - one-click setup for Windows: double-click this file.
rem Finds Re:Verse through Steam, asks whether to block Steam achievements, and creates the
rem "Re-Verse Offline" shortcut (desktop + Start menu) that starts the server and the game.
rem Undo: Uninstall.bat
cd /d "%~dp0"
if not exist reverse-offline.exe (
    echo reverse-offline.exe is not in this folder.
    echo Download it from the Releases page and put it next to this file, or build it with scripts\windows\build.bat
    echo.
    pause
    exit /b 1
)
"%~dp0reverse-offline.exe" setup %*
echo.
pause
