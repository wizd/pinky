# Windows local development build

Run `sh scripts/windows-dev.sh` from Git Bash (or `make windows-dev` when Make is installed). The script builds `build/pinky/windows-amd64/Pinky.exe` (and its installer where NSIS is installed) with MyGo, staging the LGPL FFmpeg 9 DLLs from `build/ffmpeg-windows/bin` through MyGo's resources so the build carries them beside `Pinky.exe`, then removing the temporary resources. Re-run the same command after pulling code or rebuilding. It does not start or stop the running application.

The script reads its FFmpeg libraries from `build/ffmpeg-windows/bin`; make them with `scripts/ffmpeg.sh build/ffmpeg-windows windows-amd64` (in a Docker container). Without that folder the build still runs, but the mirror then needs FFmpeg at run time: put the DLLs next to `Pinky.exe`, or set `PINKY_FFMPEG_DIR` to a folder of FFmpeg 9 libraries (both are in the README's Windows section). The script downloads nothing and does not prepare the iOS developer disk image; **Add phone › iPhone** offers the developer disk image, so the script only builds and carries the DLLs. Released packages are made by `scripts/dist.sh` and the release workflow instead, with their own LGPL FFmpeg.

## Upstream integration, 2026-12-09

The `feat/system-file-transfer` branch integrates upstream `main` at
`f1b32926`. It keeps the branch's phone and Maker file transfers, iPhone
photo import and clipboard support, custom editor refocusing, and the
Android 10 minimum-version explanation. The merge also keeps upstream's
companion signing checks and reinstall choices, separate iOS service locks,
system keyboard detection, and media scanning after every Android file push.

The local Windows build uses Go 1.27.3 and MyGo 0.11.1. Its FFmpeg 9.0.2
DLLs and their build and licence records come from the existing local Pinky
installation, staged in `build/ffmpeg-windows` for the build command above.
`CGO_ENABLED=0 go build ./...`, `go vet ./...`, and `go test ./...` pass on
Windows. No phone acceptance tests are part of this integration.
