@echo off
setlocal enabledelayedexpansion

cd /d "%~dp0.."

if not exist bin mkdir bin

echo [1/4] Building new binary while current server stays online...
go build -o bin\gemini-hands.new.exe ./cmd/gemini-hands
if errorlevel 1 (
    echo [ERROR] go build failed. Existing server was not touched.
    exit /b 1
)

echo [2/4] Stopping running gemini-hands...
if exist bin\gemini-hands.exe (
    bin\gemini-hands.exe stop
)

echo [3/4] Replacing bin\gemini-hands.exe...
set /a retries=0
:retry_move
move /Y bin\gemini-hands.new.exe bin\gemini-hands.exe >nul 2>&1
if errorlevel 1 (
    set /a retries+=1
    if !retries! GEQ 20 (
        echo [ERROR] Could not replace bin\gemini-hands.exe ^(still locked^). New binary kept at bin\gemini-hands.new.exe
        exit /b 1
    )
    timeout /t 1 /nobreak >nul
    goto retry_move
)

echo [4/4] Starting updated gemini-hands silently in background...
wscript.exe "%~dp0start-bg.vbs"
echo Done. Check status at /web/status or run: bin\gemini-hands.exe logs --follow
