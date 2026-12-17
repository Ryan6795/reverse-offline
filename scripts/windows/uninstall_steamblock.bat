@echo off
rem uninstall_steamblock.bat - restore the game's original steam_api64.dll (Windows).
rem Usage: uninstall_steamblock.bat ["<game folder>"]
setlocal
set "GAME=%~1"
if "%GAME%"=="" set "GAME=C:\Program Files (x86)\Steam\steamapps\common\Resident Evil ReVerse"
if not exist "%GAME%\.rebe-mock-steamblock" ( echo steamblock is not installed in "%GAME%" & exit /b 0 )
if exist "%GAME%\steam_api64_o.dll" (
    del /q "%GAME%\steam_api64.dll"
    move "%GAME%\steam_api64_o.dll" "%GAME%\steam_api64.dll" >nul
)
del /q "%GAME%\.rebe-mock-steamblock" "%GAME%\rebe_mock.ini" "%GAME%\rebe_achievements.log" 2>nul
echo original steam_api64.dll restored
