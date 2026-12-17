@echo off
rem install_steamblock.bat - block Steam achievement unlocks from Resident Evil Re:Verse (Windows).
rem Puts the wrapper steam_api64.dll (scripts\steamblock) in front of the game's original, kept as steam_api64_o.dll.
rem Toggle in <game>\rebe_mock.ini: [steam] block_achievements=1|0 ; log: <game>\rebe_achievements.log
rem Usage: install_steamblock.bat ["<game folder>"]    Undo: uninstall_steamblock.bat
rem NOTE: Steam "Verify integrity of game files" restores the original DLL - rerun this afterwards.
setlocal
set "GAME=%~1"
if "%GAME%"=="" set "GAME=C:\Program Files (x86)\Steam\steamapps\common\Resident Evil ReVerse"
set "WRAP=%~dp0..\steamblock\steam_api64.dll"
if not exist "%GAME%\Reverse.exe" ( echo Game not found in "%GAME%" - pass the game folder as the first argument. & exit /b 1 )
if not exist "%WRAP%" ( echo Missing %WRAP% & exit /b 1 )
if exist "%GAME%\.rebe-mock-steamblock" (
    copy /y "%WRAP%" "%GAME%\steam_api64.dll" >nul && echo steamblock updated
) else (
    if exist "%GAME%\steam_api64_o.dll" ( echo steam_api64_o.dll already exists ^(not ours^) - refusing & exit /b 1 )
    move "%GAME%\steam_api64.dll" "%GAME%\steam_api64_o.dll" >nul || exit /b 1
    copy /y "%WRAP%" "%GAME%\steam_api64.dll" >nul || exit /b 1
    type nul > "%GAME%\.rebe-mock-steamblock"
    echo steamblock installed ^(original kept as steam_api64_o.dll^)
)
if not exist "%GAME%\rebe_mock.ini" (
    > "%GAME%\rebe_mock.ini" echo [steam]
    >> "%GAME%\rebe_mock.ini" echo ; 1 = block Steam achievement unlocks ^(default^), 0 = allow
    >> "%GAME%\rebe_mock.ini" echo block_achievements=1
)
findstr /i block_achievements "%GAME%\rebe_mock.ini"
echo Start the game once and check rebe_achievements.log for "hooked ISteamUserStats".
