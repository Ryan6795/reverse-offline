@echo off
rem build.bat - build reverse-offline.exe (needs Go 1.23+ from https://go.dev/dl/)
cd /d "%~dp0..\.."
go vet ./... || exit /b 1
go build -trimpath -ldflags "-s -w" -o reverse-offline.exe ./cmd/reverse-offline || exit /b 1
echo built reverse-offline.exe
