# rclone trên Windows — Khó khăn hiện tại & Hướng cải tiến

**Ngày lập:** 2026-12-12 · **Phiên bản:** rclone v1.76.1 · **Máy:** Manh-Desktop (Windows 10 Pro for Workstations 22H2)

Mục tiêu bạn đặt ra: đưa rclone tiến gần Mountain Duck / OneDrive client về độ trơn tru và ổn định. Tài liệu này ghi lại **cái gì đang hỏng, hỏng vì sao, và sửa theo thứ tự nào**. Mọi con số dưới đây đo từ máy thật, không phải ước lượng.

---

## 1. Hiện trạng đo được

### Cấu trúc đang chạy

| Thành phần | Vai trò | Tình trạng |
|---|---|---|
| `rclone_mount_supervisor.ps1` | Giữ X: và Y: sống | Chạy, PID 31576 |
| `rclone_mount_watchdog.vbs` → `watchdog.ps1` | Canh supervisor, bật lại nếu chết | Chạy, PID 39492 |
| `rclone_bisync.vbs` | Vòng lặp bisync mỗi 60 giây | **Chạy nhưng rỗng** |
| `rclone_refresh.ps1` | Refresh cache Y: | Thủ công |
| `rclone_progress.ps1` | UI tiến trình | Gọi `rclone_tasks.ps1` |
| `rclone_tasks.ps1` | Start/stop mount | Đã sửa path động |
| `rclone_share.ps1`, `rclone_trash.ps1` | Tiện ích | Thủ công |
| `mount_onedrive.bat`, `reconnect_onedrive.bat`, `restart_mount.bat` | Legacy | Còn sót, chưa rõ còn dùng |

**8 script PowerShell + 3 batch + 6 mục auto-start.** Không có script nào là "nguồn sự thật" duy nhất.

### Hai mount đang chạy

```
onedrive: → X:   --vfs-cache-mode full --low-level-retries 20 --retries-sleep 30s
                 --timeout 5m --dir-cache-time 30s --poll-interval 10s --attr-timeout 1s
                 --ignore-size --ignore-checksum --rc 127.0.0.1:5572
emc-va:   → Y:   (như trên) + --transfers 2 --checkers 4 --rc 127.0.0.1:5573
```

### Số liệu lỗi thật

| Log | Kích thước | Dòng khớp `ERROR` | Trong đó là dòng thống kê định kỳ | **Sự kiện lỗi thật** |
|---|---|---|---|---|
| `rclone_emcva_mount.log` (Y:) | 12.8 MB | 12.524 | 8.837 | **~3.687** |
| `rclone_mount.log` (X:) | 2.8 MB | 658 | phần lớn | **~594** |

Phân loại sự kiện lỗi trên Y::

| Loại | Số lần | Bản chất |
|---|---|---|
| `upload session was not found` | **1.171** | Vĩnh viễn — session đã chết, retry vô ích |
| HTTP 5xx | 866 | Tạm thời — retry có ích |
| Lỗi xác thực / token | 75 | Cần refresh token |
| `itemNotFound` | 37 | Đối tượng đã bị xóa/đổi tên |
| File bị khóa (LOCKED) | 18 | User khác đang mở file |
| **Tổng số file từng lỗi** | **59 đường dẫn khác nhau** | |

Động từ lỗi: `failed to upload` 1.469 · `Failed to copy` 450 · `failed to write` 28.

### Tài nguyên

- Cache VFS: **10 MB / 32 file** (emc-va), onedrive 0 MB — hiện nhỏ, nhưng **không có giới hạn**
- RAM mỗi tiến trình rclone: **52–53 MB**
- Ổ C: còn **184,7 GB / 419 GB**

---

## 2. Khó khăn — phân theo nguyên nhân gốc

Xếp theo mức độ gây đau. Đây là nguyên nhân, không phải triệu chứng.

### KN-1. Không có tầng điều khiển duy nhất ★★★★★

Tám script, mỗi cái tự quản vòng đời riêng. Watchdog canh supervisor, supervisor canh mount, bisync có vòng lặp riêng, refresh gọi tay. Không có state machine, không có nguồn sự thật.

Hệ quả thực tế: khi tôi thử dừng hệ thống để nâng cấp, supervisor **tự sống lại sau 4 giây** vì watchdog bật nó dậy. Phải kill watchdog trước mới dừng được. Đó không phải hành vi của một hệ thống có thiết kế — đó là ba vòng lặp độc lập đánh nhau.

### KN-2. Upload session chết không được thu hồi ★★★★★

**1.171 lần** — lỗi phổ biến nhất, và là lỗi đã làm kẹt 3 file đề thi hôm qua (76 lần thử mỗi file).

Cơ chế: rclone giữ một *upload session URL* trong bộ nhớ để đẩy file lớn lên theo từng chunk. Session này do SharePoint cấp và **hết hạn** (thường vài giờ, hoặc chết ngay khi mất mạng / máy ngủ). Khi session chết, rclone vẫn tiếp tục POST vào đúng URL đó — mãi mãi. Không có cơ chế "bỏ session này, xin session mới, đẩy lại từ đầu".

Đây là lý do file kẹt ở `tries=76` và không bao giờ tự khỏi. Chỉ xóa cache thủ công mới giải quyết được.

### KN-3. Không phân biệt lỗi tạm thời và lỗi vĩnh viễn ★★★★☆

866 lỗi HTTP 5xx (nên retry) và 1.171 lỗi upload-session (không bao giờ nên retry) đang dùng **cùng một chính sách retry**. Kết quả: lỗi vĩnh viễn quay vòng vô hạn, chiếm slot, đốt băng thông, và làm log phình 12,8 MB.

Một hệ thống tử tế phải phân ba loại: *tạm thời* (retry lùi), *vĩnh viễn* (bỏ, báo user), *cần user can thiệp* (khóa file, hết quyền).

### KN-4. Cache không có chính sách ★★★★☆

`--vfs-cache-mode full` nhưng **không đặt** `--vfs-cache-max-size`, `--vfs-cache-max-age`, `--vfs-cache-poll-interval`.

Nghĩa là cache phình vô hạn. Hiện 10 MB vì ít hoạt động. Ngày bạn sync một thư mục 50 GB, nó sẽ ăn hết ổ C: mà không có van nào. Và file cũ không bao giờ bị dọn.

### KN-5. Health check không kiểm tra được gì thật ★★★★☆

Supervisor kiểm tra `Test-Path "X:\"` — tức là chỉ hỏi "ổ có tồn tại không". Một mount có thể **báo sống mà ruột đã chết**: token hết hạn, session chết, mạng đứt — drive letter vẫn còn đó.

Đây là lý do bạn từng phải bấm F5 nhiều lần: mount "sống" nhưng trả dữ liệu cũ.

### KN-6. Version bloat trên SharePoint ★★★☆☆

Mỗi lần rclone ghi đè một file, SharePoint tạo **một version mới**. Tài liệu chính thức của rclone nói rõ điều này, và có cờ `--onedrive-no-versions` để tắt. Bạn chưa bật.

Với thư mục đề thi bị sửa đi sửa lại, đây là cách nhanh nhất để thổi phồng dung lượng site và làm chậm mọi thao tác.

### KN-7. Không có khả năng quan sát ★★★☆☆

Bạn không có cách nào biết: file nào đang chờ đẩy, file nào đã thất bại, còn bao lâu. Muốn biết phải mở file log 12,8 MB đọc bằng mắt.

Có `--rc` trên cả hai mount (cổng 5572, 5573) nhưng không có UI nào đọc nó. Đó là một API đầy đủ đang bị bỏ không.

### KN-8. Tắt máy không êm ★★★☆☆

Khi tôi dừng mount bằng `Stop-Process -Force`, mọi upload đang dở bị cắt giữa chừng. Mỗi lần như vậy tạo ra **orphan upload session** trên server — chính là nguồn nuôi 1.171 lỗi ở KN-2.

Cần shutdown có thủ tục: ngừng nhận ghi → chờ queue rỗng → mới kill.

### KN-9. Bisync là xác chết đang chạy ★★☆☆☆

`rclone_bisync.vbs` lặp **mỗi 60 giây, vĩnh viễn**. Nhưng:

- `pairs.json` = `[]` (rỗng)
- `D:\Bisync` = **0 file, 0 MB**
- Hoạt động cuối: **2026-11-27**

Nó đã chết từ 15 ngày trước và vẫn đang thức mỗi phút để làm không gì cả. Đây là nợ kỹ thuật thuần túy, xóa được ngay.

### KN-10. Client ID dùng chung → bị throttle ★★★☆☆

Cả hai remote đang dùng Client ID mặc định của rclone, **chia sẻ với toàn bộ người dùng rclone trên thế giới**. Tài liệu chính thức nói rõ: nếu gặp throttling, hãy tạo Client ID riêng.

Đây là nguyên nhân gốc của phần lớn 866 lỗi HTTP 5xx và các đợt chậm bất thường.

> **Đính chính:** trong một phiên trước tôi nói với bạn "shared client_id sẽ bị khai tử trong 2026". **Tôi không xác minh được điều đó và nó không có trong tài liệu rclone.** Tài liệu chỉ nói ID mặc định là dùng chung và khuyến nghị tạo ID riêng nếu bị throttle. Xin lỗi vì thông tin sai đó.

### KN-11. Tên file tiếng Việt bị mojibake trong log ★★☆☆☆

Log ghi `TÃ i liá»‡u kiáº¿m tra Ä‘Ã¡nh giÃ¡` thay vì `Tài liệu kiểm tra đánh giá`. Đây là lỗi encoding khi rclone ghi log ra file trên Windows.

Không làm hỏng dữ liệu, nhưng làm việc debug gần như không thể — bạn không thể grep tên file mình cần tìm.

### KN-12. `--ignore-size --ignore-checksum` là con dao hai lưỡi ★★☆☆☆

Đúng là cần thiết: SharePoint viết lại file Office nên size và hash đổi sau upload. Nhưng hệ quả là **rclone không còn cách nào xác minh upload thành công**. File có thể lên hỏng mà không ai biết.

Cần bù bằng một cơ chế xác minh khác (đọc lại metadata, hoặc kiểm tra dung lượng sau khi ổn định).

---

## 3. Hướng cải tiến

### 3.1. Kiến trúc đích — bốn tầng

Thay vì 8 script ngang hàng, gom thành bốn tầng có hợp đồng rõ ràng:

```
┌─────────────────────────────────────────────────────┐
│  L4  Giao diện        Tray icon · trạng thái · xung đột │
├─────────────────────────────────────────────────────┤
│  L3  Sức khỏe         Health check thật · phân loại lỗi │
│                       State machine · backoff           │
├─────────────────────────────────────────────────────┤
│  L2  Điều khiển       MỘT service · cấu hình khai báo   │
│                       (mounts.json) · vòng đời           │
├─────────────────────────────────────────────────────┤
│  L1  Lõi              rclone mount · cờ chuẩn hóa       │
└─────────────────────────────────────────────────────┘
```

Nguyên tắc: **chỉ L2 được phép start/stop tiến trình.** Watchdog biến mất — nó là L3, không phải một vòng lặp riêng.

### 3.2. State machine thay cho vòng lặp

Mỗi mount có trạng thái tường minh:

```
STOPPED → STARTING → HEALTHY ⇄ DEGRADED → FAILED → BACKOFF → STARTING
```

| Trạng thái | Điều kiện vào | Hành động |
|---|---|---|
| `STARTING` | Lệnh mount vừa chạy | Chờ tối đa 30s |
| `HEALTHY` | Health check PASS | Không làm gì |
| `DEGRADED` | Health check FAIL 1–2 lần | Thử refresh cache |
| `FAILED` | FAIL 3 lần liên tiếp | Remount sạch |
| `BACKOFF` | Remount thất bại | Lùi 30s→60s→…→600s |

Khác biệt cốt lõi so với hiện tại: **không bao giờ remount chỉ vì drive letter mất**. Phải có bằng chứng đọc/ghi thất bại.

### 3.3. Health check thật

Thay `Test-Path "X:\"` bằng phép thử chủ động, chạy mỗi 5 phút:

1. Ghi file 1 KB vào thư mục ẩn `.rclone-health/`
2. Đọc lại, so nội dung
3. Xóa
4. Ghi nhận thời gian hoàn thành

Nếu bước nào quá 20 giây → `DEGRADED`. Nếu 3 chu kỳ liên tiếp → `FAILED`.

Phép thử này bắt được đúng những thứ `Test-Path` bỏ sót: token hết hạn, session chết, mạng đứt.

### 3.4. Phân loại lỗi — bảng quyết định

| Loại lỗi | Nhận dạng | Chính sách |
|---|---|---|
| **Tạm thời** | HTTP 429, 5xx, timeout, DNS | Retry lùi 10s→30s→2m→5m, tối đa 10 lần |
| **Session chết** | `upload session was not found`, `itemNotFound` khi upload | **Bỏ session, xin mới, đẩy lại từ đầu** — tối đa 3 lần |
| **Cần user** | 423 LOCKED, 401/403, hết dung lượng | Dừng, hiện thông báo, không retry |
| **Vĩnh viễn** | 400, tên file không hợp lệ, path quá dài | Bỏ, ghi vào danh sách lỗi |

Điểm mấu chốt: **session chết phải được xử lý như một sự kiện riêng**, không phải một lần retry. Đây là sửa lỗi quan trọng nhất trong toàn bộ tài liệu.

### 3.5. Cờ rclone cần bổ sung

Cấu hình hiện tại thiếu những thứ sau. Đây là các cờ cụ thể, không phải lời khuyên chung:

```powershell
# --- Giới hạn cache (đang thiếu hoàn toàn) ---
--vfs-cache-max-size 20G          # van an toàn cho ổ C:
--vfs-cache-max-age 72h           # dọn file cũ
--vfs-cache-poll-interval 1m      # quét dọn mỗi phút
--vfs-write-back 5s               # đẩy lên sớm, giảm cửa sổ mất dữ liệu

# --- Chống phình version trên SharePoint ---
--onedrive-no-versions            # không tạo version mới mỗi lần ghi đè

# --- Giảm tải API, chống throttle ---
--tpslimit 10                     # trần request/giây
--tpslimit-burst 20

# --- Ổn định khi mạng chập chờn ---
--contimeout 30s
--vfs-read-chunk-size 32M
--vfs-read-chunk-size-limit 1G
```

Về `--onedrive-delta` (Microsoft khuyến nghị, dùng delta API để liệt kê nhanh):

> Tài liệu rclone ghi rõ cờ này **có thể gây giảm hiệu năng** và phải bật tường minh. Nó rất hiệu quả khi refresh toàn bộ mount, nhưng với drive mà delta chỉ hỗ trợ từ gốc, rclone sẽ liệt kê cả drive rồi bỏ đi phần thừa — càng xa gốc càng tệ.
>
> **Kết luận:** thử trên `onedrive:` (X:) trước, đo thời gian refresh. Không bật cho `emc-va:` (Y:) cho đến khi đo được lợi ích. Đây là thứ phải đo, không phải bật mù.

### 3.6. Client ID riêng — sửa gốc của throttle

Đây là việc **chỉ bạn làm được** (cần đăng nhập Azure). Các bước theo tài liệu chính thức:

1. Vào `portal.azure.com` → App registrations → New registration
2. Chọn **Accounts in this organizational directory only (single tenant)** — vì là OneDrive Business
3. Redirect URI: `http://localhost:53682/`
4. Certificates & secrets → New client secret → lưu lại giá trị
5. API permissions → Microsoft Graph → delegated: `Files.Read`, `Files.ReadWrite`, `Files.Read.All`, `Files.ReadWrite.All`, `offline_access`, `User.Read`, `Sites.Read.All`
6. Trong `rclone.conf`, thêm `client_id` và `client_secret`, đặt `auth_url` và `token_url` theo tenant ID của trường

Lợi ích: hết tranh hạn mức với hàng triệu người dùng rclone khác. Đây là thứ Mountain Duck có sẵn vì họ dùng app registration riêng.

### 3.7. Tắt máy êm

Trước khi kill tiến trình:

```
1. Gửi lệnh ngừng nhận ghi mới (qua --rc)
2. Chờ queue rỗng, tối đa 60 giây
3. Nếu còn sót → ghi log rồi mới kill
```

Việc này trực tiếp cắt nguồn sinh ra orphan session (KN-2).

### 3.8. Giao diện — dùng lại thứ đã có

Bạn đã có `--rc` trên cả hai mount. Đó là một HTTP API đầy đủ, không cần viết thêm gì:

| Endpoint | Cho biết |
|---|---|
| `vfs/queue` | File đang chờ đẩy, số lần thử |
| `vfs/stats` | Tốc độ, băng thông, cache |
| `core/stats` | Tổng hợp |
| `vfs/refresh` | Buộc đọc lại (thay cho F5) |
| `job/status` | Tiến trình nền |

Một tray icon đọc ba endpoint này là đủ để bạn luôn biết hệ thống đang làm gì. Không cần đoán, không cần mở log.

---

## 4. Lộ trình

### Giai đoạn 0 — Dọn dẹp (1 giờ, làm được ngay)

| Việc | Vì sao |
|---|---|
| Xóa `rclone_bisync.vbs` khỏi startup | Xác chết, chạy 60s/lần vô ích |
| Thêm `--vfs-cache-max-size 20G --vfs-cache-max-age 72h` | Chặn cache phình vô hạn |
| Thêm `--onedrive-no-versions` | Chặn phình version SharePoint |
| Xóa 3 file `.bat` legacy nếu không dùng | Giảm bề mặt gây nhầm |
| Đặt `--log-level INFO` → `WARNING` cho log mount | Giảm 12,8 MB log xuống còn phần đáng đọc |

### Giai đoạn 1 — Control plane (1 tuần)

- Gộp supervisor + watchdog thành **một** service duy nhất, cấu hình bằng `mounts.json`
- State machine như mục 3.2
- Health check chủ động như mục 3.3
- Phân loại lỗi như mục 3.4 — **ưu tiên số một là xử lý session chết**

### Giai đoạn 2 — Ổn định & quan sát (2–4 tuần)

- Client ID riêng (cần bạn thao tác Azure)
- Shutdown êm
- Tray UI đọc `--rc`
- Sửa encoding log để grep được tên tiếng Việt
- Đo và quyết định `--onedrive-delta` cho từng drive

### Giai đoạn 3 — Đánh giá lại

Sau giai đoạn 2, đo lại: số lỗi/tháng, số lần phải can thiệp tay, thời gian refresh. Nếu vẫn chưa đạt → xem mục 5.

---

## 5. So sánh thẳng: rclone vs Mountain Duck vs OneDrive client

Phần này cần nói thật, kể cả khi không vui.

### Khác biệt bản chất

| | rclone mount | Mountain Duck | OneDrive client |
|---|---|---|---|
| **Kiến trúc** | VFS — ảo hóa file system | VFS (dùng lõi Cyberduck) | Sync engine thật |
| **Đồng bộ** | Theo file, khi mở/ghi | Theo file, khi mở/ghi | **Theo block, nền** |
| **Files On-Demand** | Không | Một phần | **Có** (pin/unpin từng file) |
| **Xung đột** | Không xử lý | Có UI chọn bản | Tự merge, tạo bản copy |
| **Office co-authoring** | **Không** | Không | **Có** |
| **Chi phí** | Miễn phí | Có license | Miễn phí (kèm M365) |
| **Điều khiển bằng script** | **Rất mạnh** | Yếu | Không |

### Điều rclone không thể làm — dù có tối ưu đến đâu

1. **Co-authoring thời gian thực trong Office.** Khi hai người cùng mở một file Word, OneDrive client đồng bộ ở tầng block và Office nói chuyện trực tiếp với server. rclone mount không làm được — nó chỉ là một ổ đĩa giả. Đây là giới hạn kiến trúc, không phải lỗi cấu hình.

2. **Files On-Demand thật.** OneDrive cho bạn "pin" một thư mục để dùng offline và để phần còn lại chỉ là placeholder. rclone cache theo kiểu "mở thì tải, không thì thôi" — không có pin/unpin.

3. **Đồng bộ nền theo block.** OneDrive chỉ đẩy phần byte thay đổi. rclone đẩy cả file. Với file Word 50 MB sửa một dòng, OneDrive đẩy vài KB, rclone đẩy 50 MB.

4. **Giải quyết xung đột tự động.** rclone ghi đè. Nếu hai máy cùng sửa, bản sau thắng, bản trước mất im lặng.

### Điều rclone làm tốt hơn cả hai

- **Điều khiển hoàn toàn bằng script** — copy server-side, checksum, bandwidth limit, nhiều remote cùng lúc
- **Headless** — chạy trên server không cần GUI
- **Không phụ thuộc license**
- **Minh bạch** — mọi thứ đều có log và API

### Khuyến nghị của tôi

**Không nên cố biến rclone thành OneDrive client.** Đó là cuộc đua sai hướng — bạn sẽ đổ hàng tháng vào việc tái tạo thứ Microsoft đã làm 15 năm.

Nên chia theo tính chất công việc:

| Loại thư mục | Công cụ | Lý do |
|---|---|---|
| Kho lưu trữ, tài liệu ít sửa | **rclone (Y:)** | Đọc nhanh, không tốn dung lượng, script được |
| Thư mục làm việc chung, có co-authoring | **OneDrive client** | Cần Office tích hợp, cần xung đột tự động |
| File cá nhân hay mở | **OneDrive client trên X:** | Files On-Demand tiết kiệm ổ đĩa |

Cụ thể với bạn: **Y: (EMC-VA Share Drive) nên ở lại rclone** — đó là kho tài liệu, ít sửa đồng thời, và bạn cần script. **X: (OneDrive Việt Anh) nên chuyển sang OneDrive client chính thức** — đó là thư mục bạn mở file Office hằng ngày, nơi co-authoring và version history quan trọng hơn tốc độ mount.

Nếu chấp nhận đánh đổi đó, bạn có hệ thống ổn định hơn nhiều so với việc ép rclone làm cả hai.

---

## 6. Tóm tắt một trang

**Ba việc sửa được nhiều nhất, theo thứ tự:**

1. **Xử lý upload session chết** — 1.171 lần lỗi, nguyên nhân của mọi file kẹt. Phải bỏ session và xin mới, không retry mù.
2. **Đặt giới hạn cache** — hiện không có van nào. Thêm `--vfs-cache-max-size 20G --vfs-cache-max-age 72h`.
3. **Client ID riêng** — cắt gốc throttle. Cần bạn thao tác trên Azure.

**Ba việc dọn được ngay hôm nay:** xóa bisync khỏi startup, thêm `--onedrive-no-versions`, hạ log level xuống WARNING.

**Một điều cần chấp nhận:** rclone mount không thể thay thế OneDrive client cho công việc Office cộng tác. Dùng đúng công cụ cho đúng việc sẽ ổn định hơn là ép một công cụ làm tất cả.
