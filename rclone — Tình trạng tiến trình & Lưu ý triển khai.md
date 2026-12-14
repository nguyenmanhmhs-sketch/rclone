# rclone — Tình trạng tiến trình & Lưu ý triển khai

Ngày cập nhật: `2026-12-14`  
Repo gốc: `/home/vmmint/Documents/Sync/Projects/rclone`  
Tài liệu nền: [`rclone — Tổng quan, Khó khăn & Phương án triển khai_improved.md`](./rclone%20—%20Tổng%20quan,%20Khó%20khăn%20&%20Phương%20án%20triển%20khai_improved.md)

---

## 1. Tóm tắt tình trạng tiến trình

Toàn bộ mã nguồn, bộ unit test (mock) và script PowerShell phục vụ kế hoạch `CT-01` → `CT-13` đã được triển khai trong repo. Phần biên dịch Go, chạy `go test`/`golangci-lint` và thí điểm trên máy Windows thật (`Manh-Desktop`) chưa thực hiện do môi trường VM hiện tại không cài `go`, `golangci-lint`, WinFsp và không có thông tin đăng nhập OneDrive/SharePoint thật.

| Hạng mục / Đợt | Trạng thái mã nguồn & test | Trạng thái thực thi / nghiệm thu |
|---|---|---|
| Đợt 1 · P0 (`CT-01–05`, `CT-11`, `CT-13`) | Đã viết xong mã + unit test | Chưa chạy `go test` / test thật Windows |
| Đợt 2 · P1 (`CT-06–09`, `CT-12`) | Đã viết xong mã + unit test + Win32 Tray/WebUI 6 tab | Chưa chạy `go test` / cross-compile |
| Đợt 3 · P2 (`CT-10`: BOM log, rotated logs, delta bench) | Đã viết xong mã + unit test | Chưa chạy `go test` / đo thực tế trên `X:`, `Y:` |
| Đợt 4 · Thí điểm | Đã viết `pilot-verify.ps1`, `deploy-windows.ps1 -DryRun`, test `G01–G12`, `WM_QUERYENDSESSION` | Chưa chạy trên `Manh-Desktop` |
| Đợt 5 · Vận hành chính thức | Đã chuẩn bị cơ chế Task Scheduler 1 chủ thể & `-Rollback` | Chưa cutover trên máy đích |

---

## 2. Danh mục tệp đã sửa và tạo mới

### 2.1. Lõi `rclone` (12 file sửa + 6 file tạo mới)

| Phạm vi | Tệp | Nội dung chính |
|---|---|---|
| VFS Recycle Bin (`CT-01`) | `vfs/vfscommon/options.go`, `vfs/file.go`, `vfs/file_test.go`, `vfs/vfscache/cache.go`, `vfs/vfscache/cache_test.go`, `vfs/vfscache/recycle.go`, `vfs/vfscache/recycle_windows.go`, `vfs/vfscache/recycle_other.go`, `vfs/vfscache/recycle_windows_test.go` | Flag `--vfs-recycle-bin` (mặc định `false`), `StageForRecycle` (chặn xóa file dirty/local-only thiếu vùng, bỏ qua file cloud-only clean, staging + SHA-256 + so kích thước), `MoveToRecycleBin` qua `SHFileOperationW` (bỏ tiền tố `\\?\`), `CancelWriteback` trước `o.Remove`. |
| VFS WriteBack hữu hạn (`CT-07`) | `vfs/vfscommon/options.go`, `vfs/vfscache/writeback/writeback.go`, `vfs/vfscache/writeback/writeback_test.go`, `vfs/vfscache/cache.go` | Flag `--vfs-write-back-max-tries` (mặc định `0` giữ hành vi cũ); khi `> 0` đặt `paused=true`, phân loại `errorKind` (`locked`, `auth`, `permanent`, `transient`), che token trong `lastError`, báo `uploadsPaused` trong `StatsWithPaused`/`vfs/stats`, hỗ trợ `SetExpiry` và mở khóa khi sửa file. |
| OneDrive OAuth PKCE & upload (`CT-02`, `CT-03`, `CT-06`) | `lib/oauthutil/oauthutil.go`, `lib/oauthutil/oauthutil_test.go`, `backend/onedrive/onedrive.go`, `backend/onedrive/upload_internal_test.go` | `minimal_scopes`, `use_pkce` (`AuthStyleInParams` khi không có `client_secret`), sửa `Config()` dùng cấu hình OAuth riêng, `verifyUploadedItem`, giới hạn `maxUploadSessionAttempts = 3` (`D4`), xử lý `itemNotFound` ở `dirCache`, `errUploadSessionExpired` khi 404 và kiểm tra nguồn/đích trước khi tạo lại phiên. |
| Log UTF-8 BOM (`CT-10`) | `fs/log/log.go`, `fs/log/log_test.go` | Flag `--log-file-utf8-bom` (mặc định `false`), ghi `0xEF 0xBB 0xBF` một lần đầu file mới hoặc sau rotate (`lumberjack`), không sửa log cũ, bỏ qua khi dùng JSON log (`--use-json-log`). |

### 2.2. Trình quản lý Windows `cmd/winmgr/` (23 file)

- Cấu hình, RC, log & bảo mật (`CT-04`, `CT-05`, `CT-11`, `CT-13`): `config.go`, `mounts.example.json`, `rcclient.go`, `logs.go`, `security.go`, `logs_test.go`, `security_test.go`.
- Điều phối, sức khỏe, xác thực & giao diện (`CT-08`, `CT-09`, `CT-12`): `main.go`, `manager.go`, `health.go`, `auth_browser.go`, `webui.go`, `icons_windows.go`, `icons_stub.go`, `tray_windows.go`, `tray_stub.go`, `appwindow_windows.go`, `appwindow_stub.go`, `manager_test.go`, `webui_test.go`, `tray_windows_test.go`.
- Giao diện Web nhúng (`ui/`): `index.html`, `style.css`, `app.js` (tổng `28,310` bytes, dưới ngưỡng mục tiêu 40 KB).
- Script triển khai (`scripts/`): `deploy-windows.ps1`, `pilot-verify.ps1`.

---

## 3. Kết quả kiểm tra đã thực hiện trên VM

| Kiểm tra | Kết quả | Ghi chú |
|---|---|---|
| Kiểm tra import Go bằng Python | Đạt (`Import audit clean.`) | Không phát hiện import dư trong các file đã tạo/sửa |
| Kiểm tra cú pháp JS (`node --check cmd/winmgr/ui/app.js`) | Đạt (exit 0) | Kiểm tra trước khi build Windows |
| Kiểm tra JSON (`python3 -m json.tool cmd/winmgr/mounts.example.json`) | Đạt (exit 0) | Hợp lệ cú pháp JSON |
| Kích thước tài nguyên UI (`wc -c cmd/winmgr/ui/*`) | `28,310` bytes | `app.js` 17,025 B · `index.html` 7,095 B · `style.css` 4,190 B |
| `go test` / `make quicktest` / `golangci-lint` / `GOOS=windows go build` | **Chưa chạy** | VM Linux không cài `go` và `golangci-lint` |

---

## 4. Lưu ý quan trọng trước khi biên dịch & triển khai thật

### 4.1. Cơ chế xác thực RC (`RC Auth`) đã vá
- `BuildMountArgs` trong `cmd/winmgr/config.go` bắt buộc truyền `--rc-htpasswd` cho `rclone.exe`.
- `NewManager` và `ensureRCCredentialsLocked` trong `cmd/winmgr/manager.go` đã tự xử lý hai chế độ:
  1. Nếu đặt sẵn biến môi trường `RCLONE_WINMGR_RC_USER` + `RCLONE_WINMGR_RC_PASS` và file `manager.rc_htpasswd_path` đã tồn tại: dùng trực tiếp cặp thông tin đó cho `RCClient` mà không ghi đè file.
  2. Mặc định nếu không đặt biến môi trường: tự sinh `winmgr` + mật khẩu ngẫu nhiên 24 byte trong bộ nhớ, băm bằng `golang.org/x/crypto/bcrypt` và ghi nguyên tử quyền `0600` ra `rc.htpasswd` cạnh `mounts.json` (hoặc đường dẫn `rc_htpasswd_path` cấu hình), đồng thời nạp vào `RCClient`.
- Nhờ vậy không lưu mật khẩu plaintext vào `mounts.json` và tránh lỗi `HTTP 401 Unauthorized` khi bật `--rc-htpasswd`.

### 4.2. An toàn cấu hình và dữ liệu
- **Không dùng trực tiếp `mounts.example.json` chưa chỉnh:** file mẫu đang để trống `rc_htpasswd_path`, `cache_dir` và `log_file`. Cần tạo bản `mounts.json` riêng với thư mục cache/log tách biệt cho `X:` và `Y:`.
- **Giữ nguyên các rào chắn mặc định cho tới khi kiểm thử đạt:**
  - `hard_delete` phải luôn là `false` (đã khóa kiểm tra cả trong `Config.Validate()`, `BuildMountArgs()` và `deploy-windows.ps1`).
  - Giữ `recycle_bin: false` cho tới khi nghiệm thu xong phục hồi hai lớp (`D1`) trên dữ liệu mẫu cô lập.
  - Giữ `no_versions: false` trên mọi ổ (`--onedrive-no-versions` làm mất lịch sử phiên bản SharePoint/OneDrive).
  - Giữ `ignore_size` / `ignore_checksum` tách riêng cho `Y:` (`emc-va:`), không bật đại trà sang `X:` (`D3`).
  - Không thêm lại route nhập cookie/token trình duyệt lên WebUI (`D2` đã khóa).
- **Bảo vệ ghép phiên (`D5`/`D6`):** chỉ xác nhận mã 6 ký tự trên hộp thoại Tray khi chính bạn vừa mở bảng điều khiển và thấy mã trùng trên trình duyệt; không mở `http://127.0.0.1:5588/` kèm tham số `?token=`.

### 4.3. Lưu ý khi cutover bằng PowerShell trên Windows
- Luôn chạy `pilot-verify.ps1` và `deploy-windows.ps1 -DryRun` trước để đối chiếu danh sách script, phím tắt `Startup`, registry `Run` và Scheduled Task cũ.
- Nếu máy đích từng cấu hình bisync cũ (`pairs.json = []` hoặc `D:\Bisync` rỗng), đảm bảo vòng lặp bisync đã bị tắt trước khi khởi động trình quản lý mới.
- Nếu bất kỳ bước thí điểm nào không đạt, dừng các ổ từ Tray/WebUI và chạy `deploy-windows.ps1 -Rollback` để gỡ tác vụ `RcloneWinMgr`, sau đó khôi phục từ thư mục `backup_legacy/`.

---

## 5. Thứ tự lệnh cần chạy trên máy có Go 1.26+ & Windows

### Bước 1 — Biên dịch và kiểm thử tự động (Go 1.26+)

```sh
RCLONE_CONFIG="/notfound" go test -v ./backend/onedrive/... ./lib/oauthutil/... ./vfs/... ./fs/log/... ./cmd/winmgr/...
RCLONE_CONFIG="/notfound" go test ./...
golangci-lint run ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -o build/rclone.exe .
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-H=windowsgui" -o build/rclone-winmgr.exe ./cmd/winmgr
```

### Bước 2 — Kiểm tra trước thí điểm & chạy thử `-DryRun` trên Windows (PowerShell 5.1+)

```powershell
powershell -ExecutionPolicy Bypass -File .\cmd\winmgr\scripts\pilot-verify.ps1 -InstallDir "$env:LOCALAPPDATA\rclone-winmgr" -RclonePath ".\build\rclone.exe"
powershell -ExecutionPolicy Bypass -File .\cmd\winmgr\scripts\deploy-windows.ps1 -DryRun -InstallDir "$env:LOCALAPPDATA\rclone-winmgr"
```

### Bước 3 — Thí điểm từng ổ, nghiệm thu & hoàn tác khi cần

1. Triển khai thí điểm đọc/ghi mẫu cô lập cho từng ổ (`X:`, `Y:`) theo phiếu 6.2 và `G01–G12`.
2. Khi cả hai ổ đạt yêu cầu mới đăng ký lịch khởi động duy nhất:

```powershell
powershell -ExecutionPolicy Bypass -File .\cmd\winmgr\scripts\deploy-windows.ps1 -InstallDir "$env:LOCALAPPDATA\rclone-winmgr"
```

3. Hoàn tác về trước cutover (khi có sự cố):

```powershell
powershell -ExecutionPolicy Bypass -File .\cmd\winmgr\scripts\deploy-windows.ps1 -Rollback -InstallDir "$env:LOCALAPPDATA\rclone-winmgr"
```
