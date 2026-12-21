@echo off
set VERSION=v1.1.0
echo Building QuickDrop-PC-%VERSION%.exe...
set CGO_ENABLED=0
set GOOS=windows
set GOARCH=amd64

go mod tidy
go build -ldflags="-H windowsgui -s -w -X main.AppVersion=%VERSION%" -o QuickDrop-PC-%VERSION%.exe .

if %errorlevel% equ 0 (
    echo Build successful! QuickDrop-PC-%VERSION%.exe is ready.
) else (
    echo Build failed. Make sure Go 1.22+ is installed.
)
pause
