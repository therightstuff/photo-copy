@echo off
echo === photo-copy setup ===

echo Building photo-copy...
where go >nul 2>nul
if %errorlevel% neq 0 (
    echo Error: Go is not installed. Install from https://go.dev/dl/
    exit /b 1
)

go build -o photo-copy.exe ./cmd/photo-copy
if %errorlevel% neq 0 (
    echo Build failed.
    exit /b 1
)
echo Built photo-copy.exe

where rclone >nul 2>nul
if %errorlevel% neq 0 if not defined PHOTO_COPY_RCLONE_PATH (
    echo Warning: install a trusted rclone on PATH for S3, or use the devcontainer.
)
echo.
echo Setup complete! Next steps:
echo   1. Run 'photo-copy config flickr' to set up Flickr credentials
echo   2. Run 'photo-copy config google' to set up Google credentials
echo   3. Run 'photo-copy config s3' to set up S3 credentials
