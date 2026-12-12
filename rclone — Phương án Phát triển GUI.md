# rclone — Phương án Phát triển GUI trên Windows (`rclone-winmgr.exe`)

**Ngày lập:** 2026-12-12  
**Kiến trúc mục tiêu:** Win32 System Tray + Cửa sổ Desktop nhẹ qua Edge App Mode (`msedge --app`) + Embedded Web UI (`//go:embed`)  
**Phong cách:** Gọn gàng kiểu **OneDrive / Mountain Duck**, 1 binary Go thuần duy nhất (`CGO_ENABLED=0`), tiêu tốn **< 15 MB RAM** khi thu gọn về khay hệ thống.

---

## 1. Mục tiêu & Triết lý thiết kế

### 1.1. Nguyên tắc cốt lõi
- **Một file `.exe` duy nhất (`rclone-winmgr.exe`):** Toàn bộ giao diện HTML/CSS/JS và icon nhúng thẳng vào binary bằng `//go:embed`, gọi Win32 API qua `golang.org/x/sys/windows` (đã có sẵn trong [go.mod](go.mod)) — **không thêm dependency ngoài**, không cần Node.js, Electron hay WebView2 SDK cài rời.
- **Tối ưu tài nguyên khi chạy nền:** 99% thời gian sử dụng, cửa sổ GUI được đóng xuống System Tray. Khi đóng cửa sổ, tiến trình hiển thị (Edge App Mode) thoát hoàn toàn (0 MB RAM đồ họa), chỉ còn daemon Go chạy nền dùng **< 15 MB RAM** và **~0% CPU** (tự động dừng vòng polling `--rc` tần suất cao khi không có kết nối SSE).
- **Trải nghiệm kiểu OneDrive / Mountain Duck:** Bấm chuột trái vào Tray Icon để mở bảng điều khiển nhỏ gọn (`480×700`), xem ngay trạng thái `X:` và `Y:`, các file đang đẩy hoặc tạm dừng (`paused`), sửa lỗi 1 chạm, đăng nhập OAuth trình duyệt không cần quyền Admin và mở nhanh thùng rác 2 lớp.

### 1.2. So sánh với `rclone gui` có sẵn (`cmd/gui/`)
`rclone` từ v1.74 đã có lệnh `rclone gui` ([cmd/gui/gui.go](cmd/gui/gui.go)) nhúng `dist.zip` (~297 KB), nhưng không phù hợp để chạy thường trực làm desktop companion trên Windows vì:

| Tiêu chí | `rclone gui` có sẵn | GUI mới (`rclone-winmgr.exe`) |
|---|---|---|
| **Phạm vi quản lý** | Gắn với 1 RC server đơn lẻ | Gom nhiều mount/RC port (`5572` cho `X:`, `5573` cho `Y:`) vào 1 giao diện |
| **System Tray & Cửa sổ** | Mở tab trình duyệt thường, phải giữ terminal | Native Win32 Tray Icon (đổi màu theo trạng thái) + Edge App Mode + Balloon Alert |
| **Giám sát sức khỏe** | Không có State Machine / Active Health Check | Tích hợp State Machine, `.rclone-health` 1 KB, phát hiện `NEEDS_AUTH` / `423 LOCKED` |
| **Xử lý hàng đợi lỗi** | Chỉ hiển thị thô JSON/cơ bản | Phân loại lỗi `locked`/`auth`/`permanent`/`transient`, chuyển ngữ tiếng Việt & nút *Đẩy lại* |
| **OAuth không cần Admin** | Dùng wizard CLI truyền thống | Tích hợp Wizard 2 chế độ: PKCE scope tối giản & SharePoint Browser Token (`tenant_url`) |
| **Thoát êm (Graceful)** | Tắt server ngay | Chờ `vfs/queue` xả xong (tối đa 60s) rồi mới gọi `core/quit` |

---

## 2. Kiến trúc kỹ thuật 3 thành phần

```mermaid
flowchart TD
    subgraph UI["Cửa sổ Desktop App (Edge App Mode 480x700)"]
        SPA["Embedded UI (HTML5 + CSS Variables + Vanilla JS)"]
        SSE["EventSource /api/events (1.5s khi mở cửa sổ)"]
    end

    subgraph WINMGR["rclone-winmgr.exe (Go CGO_ENABLED=0, <15MB RAM nền)"]
        Tray["Win32 System Tray (Shell_NotifyIconW + Balloon + Menu)"]
        Sec["Security Middleware (127.0.0.1 + One-Time Token + Cookie + CSRF)"]
        Web["HTTP Server & SSE Aggregator (activeSSEClients gating)"]
        Ctrl["State Machine + Health Check + Graceful Shutdown"]
        Auth["Browser Auth Wizard (PKCE + SharePoint tenant_url)"]
    end

    subgraph L1["L1: Các tiến trình rclone.exe"]
        RCX["X: onedrive (RC 127.0.0.1:5572)"]
        RCY["Y: emc-va (RC 127.0.0.1:5573)"]
    end

    Tray -->|"Left Click (One-Time Token)"| UI
    Tray -->|"Right Click Actions"| Ctrl
    SPA <-->|"REST + CSRF"| Sec
    SSE <-->|"SSE Stream"| Sec
    Sec <--> Web
    Web <--> Ctrl
    Web <--> Auth
    Ctrl <-->|"HTTP RC JSON"| RCX
    Ctrl <-->|"HTTP RC JSON"| RCY
```

### 2.1. Win32 System Tray & Thông báo (`cmd/winmgr/tray_windows.go`)
- Dùng trực tiếp Win32 API qua `golang.org/x/sys/windows` (`Shell_NotifyIconW`, `CreatePopupMenu`, `TrackPopupMenu`, `CreateMutexW` khóa Single-Instance).
- **Icon đổi màu động** theo trạng thái tổng hợp (ưu tiên mức nghiêm trọng nhất giữa `X:` và `Y:`):
  - **Đỏ (`NEEDS_AUTH` / `FAILED`):** Có ổ cần đăng nhập lại hoặc remount thất bại.
  - **Vàng (`DEGRADED` / `PAUSED`):** Health check chậm/lỗi 1–2 lần hoặc có file tạm dừng (`locked`/`permanent`).
  - **Xanh dương (`SYNCING`):** `uploadsInProgress > 0` hoặc `uploadsQueued > 0`.
  - **Xanh lá (`HEALTHY`):** Tất cả ổ bật đều khỏe, hàng đợi trống.
  - **Xám (`STOPPED`):** Tất cả ổ đang tắt.
- **Tương tác chuột:**
  - *Chuột trái:* Mở hoặc đưa cửa sổ Desktop App lên trên cùng.
  - *Chuột phải (Menu ngữ cảnh native):*
    - Mở Bảng điều khiển
    - Bật / Tắt `X: (onedrive)`
    - Bật / Tắt `Y: (emc-va)`
    - Làm mới Cache ngay (`vfs/refresh`)
    - Mở Thùng rác OneDrive / SharePoint
    - Đăng nhập lại qua Trình duyệt
    - Thoát êm (Chờ xả hàng đợi upload)
- **Balloon/Toast Notification thông minh:** Chỉ hiện thông báo khi cần user can thiệp (`423 Resource Locked`, `401/403` hết hạn token, lỗi `400` tên file không hợp lệ, hoặc báo hoàn tất xả queue khi tắt ứng dụng) — có cơ chế chống lặp thông báo cho cùng 1 file.

### 2.2. Cửa sổ Desktop App nhẹ qua Edge App Mode (`cmd/winmgr/appwindow_windows.go`)
- Khởi chạy Microsoft Edge (có sẵn trên Windows 10/11) ở chế độ ứng dụng độc lập:
  ```text
  msedge.exe --app="http://127.0.0.1:<port>/?token=<one_time_token>" --user-data-dir="%LOCALAPPDATA%\rclone-winmgr\ui-profile" --window-size=480,700
  ```
- **Vì sao cần `--user-data-dir` riêng tối giản:** Khi trình duyệt Edge chính của người dùng đang chạy sẵn, Edge bỏ qua tham số `--window-size` nếu dùng chung profile. Tách profile riêng nhẹ giúp cửa sổ luôn mở đúng kích thước compact `480×700` kiểu Mountain Duck/OneDrive, không dính tab/bookmark cá nhân và tự giải phóng toàn bộ tiến trình render ngay khi người dùng bấm nút `X` đóng cửa sổ.
- **Fallback:** Nếu `msedge.exe` không tồn tại trên hệ thống, tự động mở URL bằng trình duyệt mặc định của Windows.

### 2.3. Embedded Web Server, Aggregator & Realtime SSE (`cmd/winmgr/webui.go`)
- Frontend viết bằng **HTML5 + CSS Variables + Vanilla ES Modules** (< 40 KB tổng dung lượng, nhúng qua `//go:embed ui/*`), tự động nhận Dark/Light mode của Windows qua `@media (prefers-color-scheme: dark)` và sử dụng font hệ thống `Segoe UI Variable` / `Segoe UI`.
- **Cơ chế SSE tiết kiệm CPU (`GET /api/events`):**
  - Khi `activeSSEClients > 0` (cửa sổ đang mở): aggregator truy vấn `--rc` (`5572`, `5573`) mỗi `1.5s` (`vfs/stats`, `vfs/queue`, `core/stats`) gộp với trạng thái State Machine/Health Check và đẩy sự kiện JSON xuống UI.
  - Khi `activeSSEClients == 0` (cửa sổ đóng): **ngừng hẳn ticker `1.5s`**, chỉ duy trì Active Health Check nền mỗi `5 phút`.

### 2.4. Bảo mật Localhost (`cmd/winmgr/security.go`)
- HTTP Server chỉ bind duy nhất trên `127.0.0.1:<port>` (cổng động hoặc cấu hình trong `mounts.json`).
- **One-Time Launch Token:** Mỗi lần mở cửa sổ từ Tray, backend sinh token ngẫu nhiên 32 byte (hết hạn sau 30 giây, dùng 1 lần) gắn vào URL khởi chạy → đổi thành cookie phiên `HttpOnly; SameSite=Strict` + cấp CSRF token nhúng cho `X-WinMgr-CSRF`.
- Mọi request `POST`/`PUT` đều kiểm tra cookie phiên, header `X-WinMgr-CSRF` và đối chiếu `Origin`/`Host` đúng `127.0.0.1:<port>` để chống CSRF và DNS Rebinding.

---

## 3. Thiết kế chi tiết 6 màn hình chức năng

### 3.1. Tab Tổng quan & Thẻ Ổ đĩa (`X:`, `Y:`)

```text
+--------------------------------------------------+
|  rclone-winmgr         [● Đang đồng bộ]  [Dark]  |
| [Tổng quan] [Hàng đợi (2)] [OAuth] [Cấu hình]... |
+--------------------------------------------------+
|  TỔNG QUAN HỆ THỐNG                             |
|  ↑ Đẩy lên: 1.8 MB/s    ↓ Tải xuống: 0 KB/s     |
|  Hàng đợi: 1 đang đẩy · 1 tạm dừng (cần xử lý)  |
+--------------------------------------------------+
|  [X:] OneDrive Cá nhân (onedrive:)    [BẬT ●]   |
|  Trạng thái: ● HEALTHY (Check: 420ms)            |
|  Cache VFS:  [██░░░░░░░░] 1.2 GB / 20 GB         |
|  [Mở X:\]  [Làm mới Cache]  [Nhật ký]            |
+--------------------------------------------------+
|  [Y:] EMC-VA SharePoint (emc-va:)     [BẬT ●]   |
|  Trạng thái: ⚠ DEGRADED (1 file bị khóa)         |
|  Cache VFS:  [████░░░░░░] 4.8 GB / 20 GB         |
|  [Mở Y:\]  [Làm mới Cache]  [Xem 1 lỗi]          |
+--------------------------------------------------+
```

### 3.2. Tab Tiến trình & Xử lý Lỗi Upload (`vfs/queue`)
- Chia 3 nhóm trực quan: **Đang tải lên / Chờ đẩy**, **Tạm dừng cần xử lý (`paused = true`)**, **Vừa hoàn tất**.
- **Bảng chuyển ngữ lỗi kỹ thuật sang hướng dẫn tiếng Việt:**

| `errorKind` (từ `vfs/queue`) | Mã HTTP điển hình | Thông điệp hiển thị cho người dùng | Hành động 1-click trên UI |
|---|---|---|---|
| `locked` | `423 resourceLocked` | *"File đang được mở bởi người khác trên SharePoint/Office. Hãy đóng file rồi bấm Thử lại."* | `Đẩy lại ngay` |
| `auth` | `401` / `403` | *"Phiên đăng nhập đã hết hạn hoặc bị thu hồi. Cần đăng nhập lại qua trình duyệt."* | `Mở tab OAuth` |
| `permanent` | `400` (`invalidChars`, `pathIsTooLong`, `nameAlreadyExists`) | *"Tên file chứa ký tự không hợp lệ hoặc đường dẫn vượt 400 ký tự. Hãy đổi tên ngắn hơn."* | `Mở thư mục chứa file` |
| `transient` | `429` / `5xx` / timeout (chạm trần 10 lần) | *"Mạng hoặc SharePoint gián đoạn quá lâu nên tạm dừng để tránh tốn băng thông."* | `Đẩy lại ngay` / `Đẩy lại tất cả` |

- Nút *Đẩy lại ngay* gọi `vfs/queue-set-expiry` với `expiry = 0s` để gỡ `paused` và kích hoạt upload lại tức thì.

### 3.3. Tab Xác thực OAuth Trình duyệt (Không cần Admin — 2 chế độ)
1. **Chế độ 1 (Ưu tiên): OAuth2 PKCE + Scope tối giản (`minimal_scopes`)**
   - Chọn remote (`onedrive` / `emc-va`), nhập Client ID riêng (không cần `client_secret`), tích chọn *"Scope tối giản mức User (`Files.Read Files.ReadWrite offline_access`)"*.
   - Bấm **Đăng nhập trên Trình duyệt** → backend chạy OAuth2 PKCE S256 cục bộ trên `127.0.0.1:53682`, mở trình duyệt đăng nhập tài khoản Microsoft và tự động lưu `refresh_token` vào `rclone.conf`.
2. **Chế độ 2 (Dự phòng tuyệt đối): SharePoint Browser Session Token (`tenant_url`)**
   - Dùng khi IT tenant khóa 100% mọi OAuth app bên thứ ba (`AADSTS65001` / `AADSTS90094`).
   - Giao diện 3 bước rõ ràng:
     1. Bấm **Mở trang SharePoint/OneDrive** và đăng nhập bình thường trên trình duyệt.
     2. Bấm **Copy lệnh Console 1 dòng** (trích xuất `.driveUrl` / `.driveUrlV21` + `.driveAccessToken` / `.driveAccessTokenV21` trong DevTools Console `F12`).
     3. Dán JSON vào ô nhập và bấm **Kiểm tra & Kích hoạt** → backend xác thực thử đọc metadata gốc; nếu hợp lệ thì cập nhật `token`, `tenant_url`, `tenant_api_version`, `drive_id`, `drive_type` vào `rclone.conf` và đưa mount từ `NEEDS_AUTH` về `STARTING`.

### 3.4. Tab Cấu hình Mount & Tối ưu (`mounts.json`)
- Chỉnh trực quan từng ổ (`X:`, `Y:`): bật/tắt tự khởi động (`enabled`), `--vfs-cache-max-size` (`20G`), `--vfs-cache-max-age` (`72h`), `--vfs-write-back` (`5s`), `--vfs-write-back-max-tries` (`10`), `--tpslimit` (`10`), `--tpslimit-burst` (`20`).
- Các công tắc nhanh:
  - **Thùng rác 2 lớp (`--vfs-recycle-bin`)** — giữ file `dirty`/cached vào Windows Recycle Bin khi bấm `Delete`.
  - **Chống phình version (`--onedrive-no-versions`)** — xóa version thừa sau khi ghi đè trên SharePoint.
  - **Công cụ đo `--onedrive-delta`:** Nút *"Đo thử thời gian refresh"* gọi `vfs/refresh recursive=true`, đo và hiện số giây thực tế để người dùng quyết định có bật `--onedrive-delta` cho ổ đó hay không.

### 3.5. Tab Thùng rác 2 lớp (Windows & OneDrive)
- Nút **Mở Windows Recycle Bin** (`explorer.exe shell:RecycleBinFolder`).
- Nút **Mở Thùng rác OneDrive / SharePoint** cho từng ổ `X:`, `Y:` (mở thẳng URL Recycle Bin trên trình duyệt).
- Danh sách các file `dirty`/cached gần đây đã được chuyển an toàn vào Windows Recycle Bin khi người dùng bấm `Delete` trên ổ mount.

### 3.6. Tab Nhật ký tiếng Việt (UTF-8 Log Viewer)
- Đọc trực tiếp file log đã ghi UTF-8 BOM (hiển thị dấu tiếng Việt chuẩn xác, không mojibake).
- Bộ lọc nhanh theo ổ (`X:` / `Y:`), mức độ (`WARNING` / `ERROR`), ô tìm kiếm tên file tiếng Việt và nút **Xuất gói chẩn đoán (.zip)** (tự động ẩn `token` / `client_secret` trước khi đóng gói).

---

## 4. Đặc tả API nội bộ giữa UI và `rclone-winmgr.exe`

| Method & Path | Mục đích | Ghi chú bảo mật / Hiệu năng |
|---|---|---|
| `GET /` | Phục vụ SPA từ `//go:embed ui/*`; đổi `?token=...` lấy session cookie | One-time token 30s |
| `GET /api/events` | Luồng SSE đẩy snapshot trạng thái + `vfs/queue` mỗi `1.5s` | Tự dừng ticker khi `activeSSEClients == 0` |
| `GET /api/state` | Lấy snapshot tức thời cho lần tải đầu | Cookie session |
| `POST /api/mounts/{id}/toggle` | Bật hoặc tắt (graceful shutdown) một ổ `X:` / `Y:` | Cookie + `X-WinMgr-CSRF` |
| `POST /api/mounts/{id}/refresh` | Gọi `vfs/refresh` làm mới thư mục | Cookie + `X-WinMgr-CSRF` |
| `POST /api/mounts/{id}/bench-delta` | Đo thời gian refresh để đánh giá `--onedrive-delta` | Cookie + `X-WinMgr-CSRF` |
| `POST /api/queue/{id}/retry` | Gọi `vfs/queue-set-expiry` đẩy lại 1 file đang `paused` | Cookie + `X-WinMgr-CSRF` |
| `POST /api/queue/{id}/retry-all` | Đẩy lại toàn bộ file `paused` (hoặc theo nhóm lỗi) | Cookie + `X-WinMgr-CSRF` |
| `POST /api/auth/pkce/start` | Khởi chạy luồng OAuth2 PKCE scope tối giản qua trình duyệt | Cookie + `X-WinMgr-CSRF` |
| `POST /api/auth/browser-token/import` | Phân tích, kiểm tra và lưu SharePoint Browser Token (`tenant_url`) | Cookie + `X-WinMgr-CSRF` |
| `GET /api/config` & `PUT /api/config` | Đọc / cập nhật `mounts.json` (có kiểm tra hợp lệ) | Cookie + `X-WinMgr-CSRF` |
| `GET /api/logs` | Đọc tail & lọc log UTF-8 theo ổ / mức độ / từ khóa | Cookie session |
| `POST /api/trash/open` | Mở Windows Recycle Bin hoặc URL OneDrive Recycle Bin | Cookie + `X-WinMgr-CSRF` |
| `POST /api/app/quit` | Thoát êm toàn bộ `rclone-winmgr.exe` (xả queue <= 60s) | Cookie + `X-WinMgr-CSRF` |

---

## 5. Cấu trúc thư mục mã nguồn GUI trong `cmd/winmgr/`

```text
cmd/winmgr/
├── main.go                 # Khởi tạo Single-Instance Mutex, Config, Manager, WebUI & Tray
├── config.go               # Đọc/ghi mounts.json, sinh bộ cờ chuẩn hóa cho X: và Y:
├── mounts.example.json     # Cấu hình mẫu cho X: (onedrive) và Y: (emc-va)
├── rcclient.go             # HTTP Client gọi --rc (vfs/stats, vfs/queue, vfs/refresh, core/quit)
├── health.go               # Active Health Check (.rclone-health 1KB R/W/Del mỗi 5 phút)
├── manager.go              # State Machine, Backoff, Benchmark delta, Graceful Shutdown
├── auth_browser.go         # OAuth2 PKCE + SharePoint Browser Session Token importer
├── security.go             # One-time token, Session cookie HttpOnly, CSRF & Origin check
├── webui.go                # HTTP server 127.0.0.1, SSE aggregator, REST handlers, //go:embed ui/*
├── webui_test.go           # Unit test API, SSE gating, bảo mật CSRF/Origin & Browser Token
├── appwindow_windows.go    # Khởi chạy msedge --app với --user-data-dir riêng + fallback browser
├── tray_windows.go         # Win32 System Tray (Shell_NotifyIconW, Menu, Balloon Alert)
├── tray_stub.go            # Build stub cho Linux/macOS để chạy test/lint đa nền tảng
├── icons_windows.go        # Sinh HICON 16x16/32x32 đổi màu theo trạng thái (không cần file .ico rời)
└── ui/
    ├── index.html          # Giao diện 6 tab gọn nhẹ kiểu OneDrive / Mountain Duck
    ├── style.css           # CSS Variables hỗ trợ Windows Light/Dark mode
    └── app.js              # Vanilla ES Module nhận SSE & xử lý tương tác 1-click
```

---

## 6. Lộ trình triển khai GUI & Kế hoạch kiểm thử

### 6.1. Lộ trình 3 bước
1. **Bước 1 — Backend WebUI, Security & Aggregator:** Xây dựng `security.go`, `webui.go` (REST + SSE gating theo `activeSSEClients`), mở rộng `auth_browser.go` hỗ trợ test thử token trước khi ghi `rclone.conf`, và viết `webui_test.go`.
2. **Bước 2 — Giao diện `ui/` (6 tab):** Hoàn thiện `index.html`, `style.css`, `app.js` (< 40 KB), đảm bảo hoạt động mượt cả Light/Dark mode và hiển thị rõ hướng dẫn hành động tiếng Việt cho từng loại lỗi `vfs/queue`.
3. **Bước 3 — Win32 Tray, Icon động & Edge App Mode:** Triển khai `icons_windows.go`, `tray_windows.go`, `appwindow_windows.go` nối trực tiếp với `manager.go` (Graceful Shutdown khi bấm *Thoát êm* hoặc tắt máy Windows `WM_QUERYENDSESSION`).

### 6.2. Kiểm thử & Nghiệm thu
- **Kiểm thử tự động (trên workspace Linux):**
  - Chạy toàn bộ unit test: `RCLONE_CONFIG="/notfound" go test -v ./cmd/winmgr/...` (kiểm chứng SSE đóng/mở theo số client, từ chối request thiếu `X-WinMgr-CSRF` hoặc sai `Origin`, parse SharePoint Browser Token v2.0/v2.1, chuyển đổi trạng thái `State Machine`).
  - Cross-compile sang Windows 64-bit không cần CGO:
    ```bash
    GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-H=windowsgui" -o build/rclone-winmgr.exe ./cmd/winmgr
    ```
- **Kiểm thử thủ công trên Windows (`Manh-Desktop`):**
  1. Chạy `rclone-winmgr.exe` → kiểm tra Tray Icon hiện đúng màu trạng thái, Task Manager ghi nhận RAM nền `< 15 MB` khi đóng cửa sổ.
  2. Click trái vào Tray Icon → cửa sổ Edge App Mode mở gọn kích thước `480×700`, không thanh địa chỉ; đóng cửa sổ → tiến trình Edge UI thoát ngay.
  3. Mở khóa 1 file Office đang sửa ở máy khác để kích hoạt `423 LOCKED` → kiểm tra Tray báo Balloon Alert, tab *Hàng đợi* hiển thị hướng dẫn tiếng Việt và nút *Đẩy lại ngay* hoạt động.
  4. Kiểm tra tab *OAuth Trình duyệt* (cả PKCE lẫn dán SharePoint Browser Token), tab *Thùng rác 2 lớp* và bấm *Thoát êm* từ menu Tray.
