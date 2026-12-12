# rclone — Tổng quan Dự án, Khó khăn Hiện tại & Phương án Triển khai Giải pháp

**Ngày lập:** 2026-12-12  
**Mục tiêu:** Tổng hợp thông tin cơ bản về cấu trúc và cơ chế vận hành của `rclone`, hệ thống hóa các khó khăn thực tế khi vận hành trên Windows với OneDrive/SharePoint, và đề xuất phương án triển khai chi tiết (bao gồm vá lỗi lõi Go, xây dựng Control Plane hợp nhất, và xác thực OAuth qua trình duyệt không cần quyền Admin).

---

## 1. Thông tin cơ bản của dự án

### 1.1. Tổng quan & Công nghệ
- **Tên dự án:** Rclone (*"rsync for cloud storage"*), giấy phép MIT (mã nguồn repo hiện tại ở [VERSION](VERSION): `v1.77.0`; bản đang chạy đo được trên Windows: `v1.76.1`).
- **Ngôn ngữ & Runtime:** Viết bằng Go (`go 1.26.0` trong [go.mod](go.mod)), biên dịch ra một binary duy nhất (cùng tùy chọn nhúng qua `librclone` C shared/static lib, `gomobile`, hoặc WASM).
- **Quy mô mã nguồn:** ~1.420 file được index trong `.codegraph/codegraph.db`, hỗ trợ hơn 70 backend lưu trữ đám mây (`onedrive`, `drive`, `s3`, `b2`, `sftp`, `smb`, `webdav`...) và các virtual backend (`crypt`, `chunker`, `compress`, `combine`, `union`, `alias`, `hasher`).
- **Trên Windows:** `rclone mount` chạy thông qua `cmd/cmount` + `cgofuse` kết hợp **WinFsp** để giả lập ổ đĩa cục bộ hoặc network drive.

### 1.2. Cấu trúc thư mục & Kiến trúc lõi
| Thành phần | Đường dẫn chính | Vai trò |
|---|---|---|
| **Entry point** | `rclone.go`, `cmd/cmd.go` | Nạp toàn bộ backend (`backend/all`) và lệnh (`cmd/all`), gọi `cmd.Main()`. |
| **Core interfaces & Registry** | `fs/types.go`, `fs/features.go`, `fs/registry.go` | Định nghĩa `fs.Fs`, `fs.Object`, `fs.Features` (các năng lực tùy chọn như `Copy`, `Move`, `ChangeNotify`, `Shutdown`), đăng ký plugin qua `init()` + `fs.Register()`. |
| **Truyền tải & Đồng bộ** | `fs/operations/`, `fs/sync/`, `fs/march/` | Pipeline `checkers` / `transfers` / `deleters` / `renamers` cho `copy`, `sync`, `move`. |
| **Hạ tầng dùng chung** | `lib/rest`, `lib/pacer`, `lib/dircache`, `lib/oauthutil`, `fs/fserrors`, `fs/log` | HTTP REST client, điều tiết tốc độ & retry/backoff, cache ID thư mục, OAuth2 & làm mới token nền, phân loại lỗi, logging & xoay vòng file (`lumberjack`). |
| **VFS & Cache đĩa** | `vfs/vfs.go`, `vfs/vfscache/`, `vfs/vfscache/writeback/`, `vfs/rc.go` | Áo hóa hệ thống tệp cho `mount`/`serve`: directory cache trên RAM, sparse file cache trên đĩa (`off`/`minimal`/`writes`/`full`), hàng đợi ghi bất đồng bộ `WriteBack` (min-heap). |
| **Mount & Remote Control** | `cmd/mountlib/`, `cmd/cmount/`, `fs/rc/rcserver/` | Đóng gói mount FUSE/WinFsp và cung cấp HTTP/JSON RPC API (`--rc`) cho giám sát/điều khiển (`vfs/stats`, `vfs/queue`, `vfs/refresh`, `core/quit`...). |
| **Backend OneDrive / SharePoint** | `backend/onedrive/onedrive.go`, `backend/onedrive/api/types.go` | Làm việc với Microsoft Graph API & SharePoint (`createUploadSession`, `uploadFragment`, `shouldRetry`, `NoVersions`, `ListR` delta, `sharePointClient`). |

### 1.3. Quy chuẩn phát triển quan trọng (theo `AGENTS.md` & `CONTRIBUTING.md`)
- Giữ tương thích ngược hành vi CLI/RC; không đưa hack riêng cho một backend vào `fs/` hay `vfs/`.
- Mọi logic backend đặt tập trung trong `backend/<tên>/<tên>.go` (chỉ tách API struct vào `api/types.go`), tái sử dụng `lib/*` và `fs/fserrors`.
- Kiểm thử bằng `RCLONE_CONFIG="/notfound" go test ./...` (`make quicktest`) và `golangci-lint run ./...`.

---

## 2. Khó khăn đang gặp phải

### 2.1. Hiện trạng vận hành thực tế trên Windows (`Manh-Desktop`)
Dữ liệu đo thực tế từ [rclone — Khó khăn hiện tại & Hướng cải tiến.md](rclone%20%E2%80%94%20Kh%C3%B3%20kh%C4%83n%20hi%E1%BB%87n%20t%E1%BA%A1i%20%26%20H%C6%B0%E1%BB%9Bng%20c%E1%BA%A3i%20ti%E1%BA%BFn.md):
- **2 mount đang chạy:** `onedrive:` → `X:` (`--rc 127.0.0.1:5572`) và `emc-va:` → `Y:` (`--rc 127.0.0.1:5573`), dùng `--vfs-cache-mode full --ignore-size --ignore-checksum`.
- **Quản lý phân mảnh:** 8 script PowerShell + 3 batch + 6 mục auto-start cạnh tranh vòng đời nhau (watchdog tự bật lại supervisor sau 4s khi muốn dừng), cộng thêm `rclone_bisync.vbs` chạy lặp mỗi 60s dù `pairs.json = []` và `D:\Bisync` rỗng.
- **Số liệu lỗi đo được trên `Y:` (`rclone_emcva_mount.log` 12,8 MB):**
  - ~3.687 sự kiện lỗi thật trên 59 đường dẫn, gồm: **1.171 lần** `upload session was not found`, **866 lần** HTTP 5xx, **75 lần** lỗi xác thực/token, **37 lần** `itemNotFound`, **18 lần** file bị khóa (`423 LOCKED`).

### 2.2. Nguyên nhân gốc trong mã nguồn & cấu hình (`KN-1` → `KN-13`)
1. **`KN-1` — Thiếu tầng điều khiển duy nhất:** Nhiều script độc lập, không có state machine, không có nguồn cấu hình sự thật duy nhất (`mounts.json`).
2. **`KN-2` — Upload session chết không được thu hồi trong một lượt upload:** Trong `backend/onedrive/onedrive.go` (`uploadFragment`), HTTP `404` trả `fserrors.NoLowLevelRetryError`, khiến `operations.Copy` dừng lượt truyền ngay lập tức thay vì xin `createUploadSession` mới; nếu `dirCache` giữ ID thư mục cha cũ trên SharePoint (`itemNotFound`), cache ID cũng không tự flush để lấy lại.
3. **`KN-3` — VFS WriteBack retry vô hạn không phân biệt loại lỗi:** Trong `vfs/vfscache/writeback/writeback.go` (`WriteBack.upload()`), **mọi lỗi** (kể cả lỗi vĩnh viễn như `400`, `401/403`, `423 LOCKED`, hay session hỏng liên tiếp) đều bị đẩy ngược vào min-heap với backoff tối đa 5 phút và lặp lại mãi mãi (`tries=76`), chiếm slot `--transfers` và làm phình log.
4. **`KN-4` — Cache VFS không có chính sách giới hạn:** Thiếu `--vfs-cache-max-size`, `--vfs-cache-max-age`, `--vfs-cache-poll-interval`, khiến `vfs/vfscache/cache.go` (`cleaner`) không kích hoạt `purgeOverQuota()` / `purgeClean()`.
5. **`KN-5` — Health check giả:** Chỉ dùng `Test-Path "X:\"` kiểm tra drive letter tồn tại, bỏ sót trường hợp mount còn ổ đĩa nhưng token chết, session hỏng hoặc mất kết nối.
6. **`KN-6` — Phình version trên SharePoint:** Chưa bật `--onedrive-no-versions` (`NoVersions` trong `backend/onedrive/onedrive.go`).
7. **`KN-7` — Thiếu khả năng quan sát:** Đã mở `--rc` (`5572`, `5573`) nhưng chưa có UI/Tray đọc `vfs/queue`, `vfs/stats`, `core/stats`.
8. **`KN-8` — Tắt máy không êm:** Dùng `Stop-Process -Force` cắt ngang các upload đang chạy, tạo thêm orphan upload session trên server.
9. **`KN-9` — Bisync chạy rỗng vô ích:** Vòng lặp 60s tiêu tốn tài nguyên không có mục đích.
10. **`KN-10` — Dùng chung Client ID mặc định & rào cản quyền Admin M365:** Client ID dùng chung dễ bị Microsoft throttle (866 lỗi 5xx) và sẽ bị giới hạn nặng từ 01/04/2027 (như cảnh báo trong `lib/oauthutil/oauthutil.go`), nhưng khi người dùng tự tạo App trên tenant trường học/công ty lại dễ bị chặn bởi chính sách **"Need admin approval"** (`AADSTS65001` / `AADSTS90094`).
11. **`KN-11` — Mojibake tiếng Việt trong log Windows:** File log UTF-8 không có BOM khiến PowerShell 5.1 / Notepad hiển thị sai dấu tiếng Việt, gây khó khăn khi grep/tra cứu.
12. **`KN-12` — Rủi ro của `--ignore-size --ignore-checksum`:** Bắt buộc bật vì SharePoint tự viết lại metadata file Office sau upload, nhưng rclone mất cơ chế phát hiện file lên 0-byte hoặc hỏng.
13. **`KN-13` — Xóa file (`Delete`) chưa đưa vào Windows Recycle Bin & nguy cơ mất file chưa kịp upload:** Trên ổ mount `cmd/cmount`, mọi thao tác xóa (kể cả bấm phím `Delete` trong Windows Explorer) đi qua `Unlink`/`Rmdir` → `vfs/file.go` (`File.Remove`): bản trên cloud được chuyển vào Recycle Bin của OneDrive/SharePoint (khi không bật `--onedrive-hard-delete`), nhưng **không có bản nào vào Windows Recycle Bin (`$Recycle.Bin`)**. Đặc biệt, nếu file mới tạo/sửa ở local **chưa kịp upload lên server** (`wasWriting == true`, `f.o == nil`) mà người dùng bấm `Delete`, `cache.Remove` xóa thẳng bản cache trên đĩa dẫn đến mất dữ liệu hoàn toàn ở cả hai nơi.

---

## 3. Phương án triển khai giải pháp chi tiết

Kiến trúc đích gồm **4 tầng** kết hợp giữa **vá lõi Go của `rclone`** và **1 binary Control Plane duy nhất (`rclone-winmgr.exe`)** viết bằng Go thuần (`CGO_ENABLED=0`, không thêm dependency ngoài vào `go.mod`).

```text
┌───────────────────────────────────────────────────────────────────────┐
│ L4  Giao diện       Win32 Tray Icon · Web Dashboard · Browser Auth    │
├───────────────────────────────────────────────────────────────────────┤
│ L3  Sức khỏe        State Machine · Active Health Check (.rclone-health)│
│                     Phát hiện lỗi Auth/Locked/Permanent qua --rc      │
├───────────────────────────────────────────────────────────────────────┤
│ L2  Điều khiển      rclone-winmgr.exe (1 binary, Single-Instance)     │
│                     mounts.json (X:, Y: độc lập) · Graceful Shutdown  │
├───────────────────────────────────────────────────────────────────────┤
│ L1  Lõi rclone.exe  VFS WriteBack giới hạn retry & paused state       │
│                     OneDrive tự tái tạo Upload Session + PKCE + BOM   │
└───────────────────────────────────────────────────────────────────────┘
```

### 3.1. Phần A — Sửa lỗi lõi trong mã nguồn Go của `rclone` (L1)

#### 1) Backend OneDrive ([`backend/onedrive/onedrive.go`](backend/onedrive/onedrive.go) & [`lib/oauthutil/oauthutil.go`](lib/oauthutil/oauthutil.go))
- **Tự động thu hồi & tái tạo Upload Session chết (`KN-2`):**
  - Tạo sentinel error `errUploadSessionExpired` khi `uploadFragment` hoặc `getPosition` gặp HTTP `404`.
  - Trong `createUploadSession`: nếu gặp HTTP `404` (`itemNotFound`), gọi `o.fs.dirCache.FlushDir(path.Dir(o.remote))` và gọi lại 1 lần để làm mới ID thư mục cha.
  - Trong `uploadMultipart`: bọc vòng upload chunk với tối đa `3` lần tạo session mới (`maxUploadSessionAttempts = 3`). Khi gặp `errUploadSessionExpired`, hủy session cũ nếu cần, tua lại reader về byte `0` (qua `io.Seeker` hoặc mở lại từ `fs.UnWrapObjectInfo(src).(fs.Object)` trong VFS cache), xin session mới và đẩy lại từ đầu. Nếu cả 3 session liên tiếp đều chết `404`, bọc `fserrors.NoRetryError(err)` để thoát vòng lặp.
- **Phân loại lỗi chuẩn trong `shouldRetry` (`KN-3`):**
  - `HTTP 400` (`invalidRequest`, `nameAlreadyExists`, `invalidChars`, `pathIsTooLong`) → `fserrors.NoRetryError`.
  - `HTTP 401/403` (không phải `expired_token` hoặc `Unable to initialize RPS`) → `fserrors.NoRetryError` (cần user đăng nhập lại).
  - `HTTP 423` (`resourceLocked`) → `fserrors.NoRetryError` kèm nhận diện khóa file để UI báo user đóng file Office.
- **Xác minh hậu upload (`KN-12`):**
  - Cuối `uploadMultipart` và `uploadSinglepart`: kiểm tra `info != nil && info.ID != ""`, và nếu `src.Size() > 0 && info.Size == 0` thì trả `fserrors.RetryError` để từ chối file 0-byte.
- **OAuth2 PKCE & Scope tối giản qua trình duyệt (tránh xin quyền Admin):**
  - Thêm option `minimal_scopes` (chỉ xin `Files.Read Files.ReadWrite offline_access`, bỏ `Sites.Read.All`, `Files.Read.All`, `Files.ReadWrite.All`).
  - Trong `makeOauthConfig`: khi chạy Public Client (`client_id != ""` và `client_secret == ""`), tự bật `UsePKCE = true` và `AuthStyle = oauth2.AuthStyleInParams`. Sửa `Config()` dùng cấu hình từ `makeOauthConfig(ctx, opt)` thay vì biến toàn cục `oauthConfig`.
  - Trong `lib/oauthutil/oauthutil.go` (`ScopedTokenSource.Token`): dùng `AuthStyleInParams` khi `ClientSecret == ""` để lấy SharePoint host token không cần secret.

#### 2) VFS WriteBack & RC ([`vfs/vfscommon/options.go`](vfs/vfscommon/options.go), [`vfs/vfscache/writeback/writeback.go`](vfs/vfscache/writeback/writeback.go), [`vfs/rc.go`](vfs/rc.go))
- Thêm cờ `--vfs-write-back-max-tries` (mặc định `0` để giữ nguyên tương thích ngược; đặt `10` trong `mounts.json`).
- Bổ sung vào `writeBackItem` và JSON trả về của `vfs/queue`:
  - `lastError` (`string`), `errorKind` (`transient` | `auth` | `locked` | `permanent`), `paused` (`bool`).
- Khi `WriteBack.upload()` nhận `fserrors.IsNoRetryError(err)`, `fserrors.IsFatalError(err)`, hoặc `WriteBackMaxTries > 0 && tries >= WriteBackMaxTries`:
  - Đánh dấu `paused = true` và **ngừng đẩy item vào min-heap retry** (chấm dứt vòng lặp `tries=76`, giải phóng slot `--transfers`, ngừng phình log).
  - **Không xóa file dirty trong cache đĩa** — giữ nguyên an toàn dữ liệu và hiển thị rõ trên `vfs/queue`.
  - Item tự động gỡ `paused` và đẩy lại ngay khi file được sửa đổi (`Add(..., modified=true, ...)`) hoặc khi người dùng bấm *"Thử lại"* trên UI (gọi `vfs/queue-set-expiry`).

#### 3) Logging tiếng Việt trên Windows ([`fs/log/log.go`](fs/log/log.go))
- Thêm cờ `--log-file-utf8-bom`: tự động ghi 3 byte UTF-8 BOM (`0xEF 0xBB 0xBF`) vào đầu file log mới tạo/sau khi rotate trên Windows để PowerShell 5.1 và Notepad đọc chuẩn Unicode tiếng Việt (`KN-11`).

#### 4) Thùng rác 2 lớp Windows & OneDrive — Cách A ([`vfs/file.go`](vfs/file.go), [`vfs/vfscache/cache.go`](vfs/vfscache/cache.go), [`vfs/vfscommon/options.go`](vfs/vfscommon/options.go))
- **Phía OneDrive / SharePoint:** Khóa mặc định `hard_delete = false` trong `mounts.json` để mọi thao tác xóa file đã đồng bộ trên cloud luôn gọi `DELETE` chuẩn, tự động chuyển vào **OneDrive/SharePoint Recycle Bin** (không xóa vĩnh viễn).
- **Phía Windows Recycle Bin (`KN-13`):** Bổ sung cờ `--vfs-recycle-bin` (triển khai an toàn, không tải lại file lớn từ cloud):
  - Trước khi `vfs/file.go` (`File.Remove`) gọi `cache.Remove` xóa file khỏi cache đĩa, kiểm tra xem file có đang nằm đầy đủ hoặc ở trạng thái `dirty` (chưa upload xong) trong VFS cache hay không.
  - Nếu có dữ liệu đầy đủ hoặc `dirty` trong cache local, thay vì xóa trực tiếp: di chuyển bản cache sang thư mục staging cục bộ trên ổ vật lý (giữ đúng tên file gốc) rồi gọi Win32 API (`SHFileOperationW` với cờ `FO_DELETE | FOF_ALLOWUNDO | FOF_NOCONFIRMATION | FOF_SILENT`, dùng đường dẫn local để **tránh deadlock re-entrant I/O** vào chính `cmount`), đưa file vào **Windows Recycle Bin**.
  - Nếu file đã có mặt đầy đủ trên cloud (`f.o != nil`), tiếp tục gọi `f.o.Remove` để đưa bản cloud vào **OneDrive Recycle Bin**; nếu file chưa từng upload (`f.o == nil`), bản local vẫn được bảo toàn trong **Windows Recycle Bin** để khôi phục ngay khi bấm nhầm `Delete`.

---

### 3.2. Phần B — Xác thực Trình duyệt 2 chế độ (Không cần Admin M365)

1. **Chế độ 1 (Ưu tiên): OAuth2 PKCE + Scope tối giản**
   - Người dùng dùng trình duyệt cá nhân tạo Public App Registration miễn phí (Multitenant, Redirect URI `http://localhost:53682/`, bật *Allow public client flows*, không cần secret), đăng nhập tài khoản trường trên trình duyệt với scope mức user (`Files.Read Files.ReadWrite offline_access`). Vẫn có `refresh_token` tự gia hạn và Client ID riêng giúp hết bị throttle (`KN-10`).
2. **Chế độ 2 (Dự phòng tuyệt đối): SharePoint Browser Session Token (`tenant_url`)**
   - Nếu IT trường khóa hoàn toàn mọi OAuth app bên thứ ba (`AADSTS65001` / `AADSTS90094`), dùng chính phiên đăng nhập SharePoint/OneDrive hợp lệ trong trình duyệt (đã được hỗ trợ gốc qua `tenant_url` + `tenant_api_version`).
   - Web UI của `rclone-winmgr.exe` cung cấp hướng dẫn 1 bước trích xuất `.driveUrl` / `.driveUrlV21` và `.driveAccessToken` / `.driveAccessTokenV21` từ DevTools Console, tự động ghi an toàn vào `rclone.conf` và khởi động lại mount. Khi token hết hạn, L3 đưa mount vào trạng thái `NEEDS_AUTH` và bật thông báo Tray để làm mới tức thì.

---

### 3.3. Phần C — Control Plane hợp nhất `rclone-winmgr.exe` (`cmd/winmgr/`)

| Module | Trách nhiệm chính |
|---|---|
| `cmd/winmgr/config.go` & `mounts.example.json` | Nguồn cấu hình duy nhất khai báo `X:` (`onedrive`) và `Y:` (`emc-va`) với `"enabled"` độc lập, khóa `hard_delete = false` và chuẩn hóa bộ cờ (`--vfs-cache-max-size 20G`, `--vfs-cache-max-age 72h`, `--vfs-cache-poll-interval 1m`, `--vfs-write-back 5s`, `--vfs-write-back-max-tries 10`, `--vfs-recycle-bin`, `--onedrive-no-versions`, `--tpslimit 10`, `--tpslimit-burst 20`, `--contimeout 30s`, `--vfs-read-chunk-size 32M`, `--vfs-read-chunk-size-limit 1G`, `--log-level WARNING`, `--log-file-max-size 10M`, `--log-file-max-backups 3`, `--log-file-utf8-bom`, `--cache-dir` riêng từng ổ). |
| `cmd/winmgr/rcclient.go` | Gọi HTTP RC (`127.0.0.1:5572` / `5573`): `vfs/stats`, `vfs/queue`, `vfs/queue-set-expiry`, `vfs/refresh`, `vfs/forget`, `core/stats`, `core/quit`. |
| `cmd/winmgr/health.go` | **Active Health Check (KN-5):** Mỗi 5 phút (timeout 20s/bước) ghi file 1 KB vào `<Drive>:\.rclone-health\probe.tmp`, đọc lại đối chiếu byte, xóa file và đo độ trễ; kết hợp kiểm tra `vfs/queue` để bắt sớm lỗi `auth` / `locked`. |
| `cmd/winmgr/manager.go` | **State Machine:** `STOPPED → STARTING → HEALTHY ⇄ DEGRADED → FAILED → BACKOFF` (`30s → 60s → ... → 600s`) + `NEEDS_AUTH` + `STOPPING`. **Graceful Shutdown (KN-8):** bắt `WM_QUERYENDSESSION`/Stop → chờ `vfs/queue` xả xong tối đa 60s → gọi `core/quit`. Lệnh `bench-refresh` đo thời gian refresh để quyết định `--onedrive-delta` cho từng ổ. |
| `cmd/winmgr/auth_browser.go` | Xử lý 2 chế độ xác thực trình duyệt (PKCE & SharePoint Browser Token) và cập nhật `rclone.conf`. |
| `cmd/winmgr/tray_windows.go`, `webui.go`, `main.go` | Khóa Single-Instance Win32 Mutex; System Tray Icon + Balloon Alert + Menu nhanh (gồm nút mở nhanh **Thùng rác OneDrive/SharePoint**); Web Dashboard nội bộ (`127.0.0.1`) xem hàng đợi, retry file lỗi, bật/tắt `X:`/`Y:`. Xem chi tiết kiến trúc GUI tại [rclone — Phương án Phát triển GUI.md](rclone%20%E2%80%94%20Ph%C6%B0%C6%A1ng%20%C3%A1n%20Ph%C3%A1t%20tri%E1%BB%83n%20GUI.md). |
| `cmd/winmgr/scripts/deploy-windows.ps1` | Dọn dẹp Giai đoạn 0: sao lưu 8 `.ps1` + 3 `.bat` + `.vbs` cũ vào `backup_legacy/`, tắt vòng lặp `rclone_bisync.vbs` (`KN-9`), đăng ký duy nhất 1 tác vụ auto-start non-elevated cho `rclone-winmgr.exe`. |

---

## 4. Kế hoạch kiểm thử & Xác minh

1. **Unit test tự động (trên workspace):**
   - `RCLONE_CONFIG="/notfound" go test -v ./backend/onedrive/... ./lib/oauthutil/... ./vfs/... ./fs/log/... ./cmd/winmgr/...`
   - Kiểm chứng: tái tạo session `404` ở chunk giữa, cắt sau 3 lần `404`, phân loại `400`/`401`/`403`/`423`, `WriteBack` tạm dừng và khôi phục qua `SetExpiry`, UTF-8 BOM log, State Machine & Browser Token parser.
2. **Cross-compile sang Windows 64-bit:**
   - `GOOS=windows GOARCH=amd64 go build -o build/rclone.exe .`
   - `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-H=windowsgui" -o build/rclone-winmgr.exe ./cmd/winmgr`
3. **Nghiệm thu trên Windows (`Manh-Desktop`):**
   - Chạy `deploy-windows.ps1 -DryRun` rồi triển khai thật; xác nhận `X:`/`Y:` lên `HEALTHY`, log đọc đúng tiếng Việt, Browser Auth Wizard hoạt động, lưu file Office đẩy qua `vfs/queue` thành công và *Thoát êm* xả sạch hàng đợi trước khi đóng.
   - Bấm phím `Delete` trên 1 file đang `dirty`/đã cache và 1 file đã đồng bộ trên cloud: kiểm chứng file `dirty`/đã cache xuất hiện trong **Windows Recycle Bin**, file trên cloud xuất hiện trong **OneDrive/SharePoint Recycle Bin**, và nút mở nhanh Thùng rác OneDrive trên Tray/Dashboard hoạt động đúng.
