# Phần 1. Bản đã cải thiện

## 1. rclone — Tổng quan dự án, khó khăn hiện tại và phương án triển khai

**Ngày lập và thẩm định** · 12/12/2026 · **Máy đích** · `Manh-Desktop` · **Phạm vi** · Windows, OneDrive/SharePoint.

[TỪ FILE] Hiện tại đây là **bộ cấu hình và quy trình vận hành rclone** bằng script. Hai tiến trình mount cung cấp ổ X: và Y:. Chưa có bằng chứng một GUI tự phát triển đang vận hành. Đích triển khai gồm **bản vá lõi Go** và **trình quản lý bao bọc rclone** tên `rclone-winmgr.exe`. Mục tiêu là giữ được bản sửa chưa tải lên, phục hồi truyền tệp, quản lý hai ổ độc lập và đăng nhập qua trình duyệt với ít quyền nhất có thể.

**Giới hạn bằng chứng.** [TỪ FILE] Số đo, đường dẫn mã và phương án gốc dưới đây lấy từ tài liệu đính kèm. Không có log thô, repo hay kết quả chạy thử đi kèm. [chưa xác minh] Không coi lỗi tiềm ẩn là sự cố mất dữ liệu đã xảy ra. Các bước thực hiện, mức ưu tiên và tiêu chí nghiệm thu là đề xuất thẩm định. D1–D6 ở Phần 4 còn chờ quyết định.

**Phạm vi tích hợp GUI.** [TỪ FILE] Phương án `rclone — Phương án Phát triển GUI.md` được tích hợp vào lớp điều khiển và giao diện ở 5.4–5.9, kiểm thử ở 6.4. Sáu tab dùng chung biện pháp an toàn của mục 2 và 4. Ba cải tiến CT-11–13 bổ sung cho CT-01–10. Không có log sự cố GUI mới để tăng số lỗi KN.

### 1.1. Nền tảng và luồng xử lý

[TỪ FILE] Rclone (*"rsync for cloud storage"*), MIT, biên dịch Go thành một binary. [VERSION](VERSION) ghi `v1.77.0`, [go.mod](go.mod) ghi `go 1.26.0`. Bản đo trên Windows là `v1.76.1`. Khoảng 1.420 tệp được lập chỉ mục trong `.codegraph/codegraph.db`. Hơn 70 backend, gồm `onedrive`, `drive`, `s3`, `b2`, `sftp`, `smb`, `webdav` và các backend ảo `crypt`, `chunker`, `compress`, `combine`, `union`, `alias`, `hasher`. Tùy chọn nhúng gồm `librclone` C shared/static lib, `gomobile`, WASM.

[NGUỒN: https://rclone.org/changelog/, 12/12/2026] Bản phát hành `v1.76.1` ngày 09/12/2026 có thay đổi kiểm tra Host/Origin của RC và sửa lỗi lộ bí mật. [chưa xác minh] `v1.77.0` chỉ là nhãn repo trong file. Đối chiếu commit, tag và binary trước khi quy kết hành vi cho từng bản (B1).

[TỪ FILE] Luồng ghi đi từ Explorer/Office qua WinFsp → `cgofuse` → `cmd/cmount` → VFS → cache đĩa → WriteBack → backend OneDrive → Microsoft Graph/SharePoint. [NGUỒN: https://rclone.org/commands/rclone_mount/, 12/12/2026] Tệp đóng và hết khoảng chờ ghi mới đủ điều kiện tải lên. Đọc lại qua ổ mount có thể chỉ đọc cache. **Lưu được trên ổ chưa chứng minh cloud đã nhận bản mới.**

| Thành phần | Đường dẫn trong repo [TỪ FILE] | Vai trò |
|---|---|---|
| Khởi động | `rclone.go`, `cmd/cmd.go` | Nạp `backend/all`, `cmd/all`, gọi `cmd.Main()` |
| Giao diện | `fs/types.go`, `fs/features.go`, `fs/registry.go` | `fs.Fs`, `fs.Object`, `fs.Features`, `init()`, `fs.Register()` |
| Năng lực | `fs/features.go` | `Copy`, `Move`, `ChangeNotify`, `Shutdown` |
| Truyền tệp | `fs/operations/`, `fs/sync/`, `fs/march/` | `checkers`, `transfers`, `deleters`, `renamers` |
| Hạ tầng | `lib/rest`, `lib/pacer`, `lib/dircache`, `lib/oauthutil` | REST, backoff, ID thư mục, OAuth2 |
| Lỗi và log | `fs/fserrors`, `fs/log` | Phân loại lỗi, xoay log bằng `lumberjack` |
| VFS | `vfs/vfs.go`, `vfs/vfscache/`, `vfs/vfscache/writeback/`, `vfs/rc.go` | Cache RAM, đĩa, min-heap WriteBack cho `mount`/`serve` |
| Mount và RC | `cmd/mountlib/`, `cmd/cmount/`, `fs/rc/rcserver/` | FUSE/WinFsp và HTTP/JSON RPC |
| OneDrive | `backend/onedrive/onedrive.go`, `backend/onedrive/api/types.go` | `createUploadSession`, `uploadFragment`, `shouldRetry`, `NoVersions`, `ListR` delta, `sharePointClient` |

### 1.2. Hiện trạng và bằng chứng

Dữ liệu đo thực tế từ [rclone — Khó khăn hiện tại & Hướng cải tiến.md](rclone%20%E2%80%94%20Kh%C3%B3%20kh%C4%83n%20hi%E1%BB%87n%20t%E1%BA%A1i%20%26%20H%C6%B0%E1%BB%9Bng%20c%E1%BA%A3i%20ti%E1%BA%BFn.md):

- [TỪ FILE] **2 mount đang chạy:** `onedrive:` → `X:` (`--rc 127.0.0.1:5572`) và `emc-va:` → `Y:` (`--rc 127.0.0.1:5573`), dùng `--vfs-cache-mode full --ignore-size --ignore-checksum`.
- **Quản lý phân mảnh:** 8 script PowerShell + 3 batch + 6 mục auto-start cạnh tranh vòng đời nhau (watchdog tự bật lại supervisor sau 4s khi muốn dừng), cộng thêm `rclone_bisync.vbs` chạy lặp mỗi 60s dù `pairs.json = []` và `D:\Bisync` rỗng.
- **Số liệu lỗi đo được trên `Y:` (`rclone_emcva_mount.log` 12,8 MB):**
  - ~3.687 sự kiện lỗi thật trên 59 đường dẫn, gồm: **1.171 lần** `upload session was not found`, **866 lần** HTTP 5xx, **75 lần** lỗi xác thực/token, **37 lần** `itemNotFound`, **18 lần** file bị khóa (`423 LOCKED`).

[TỪ FILE] `tries=76` là dấu hiệu thử lại nhiều lần. Năm nhóm trên cộng số học thành 2.167 lượt. [chưa xác minh] Chưa biết khoảng đo, quy tắc đếm hay giao giữa nhóm. Không suy ra số tệp hỏng, số phiên độc lập hoặc số lỗi còn lại. Log của Y: không đại diện cho X:. Mọi KN thiếu log riêng dùng B2 [cần bổ sung] thay cho log giả định.

**Môi trường dùng trong bảng KN.** [TỪ FILE] M = Windows `Manh-Desktop`, rclone `v1.76.1`, WinFsp, VFS `full`. MX = M với `onedrive:` → `X:`, MY = M với `emc-va:` → `Y:`. [cần bổ sung] B1 gồm bản Windows, WinFsp, loại drive, luồng xác thực và tham số thật theo từng PID. Các điều kiện tái hiện dưới đây là bài thử, trừ sự kiện đã ghi ở 1.2.

## 2. Quy trình an toàn dùng chung

### 2.1. Chụp hiện trạng, chỉ đọc

[NGUỒN: https://rclone.org/commands/rclone_version/, 12/12/2026] [NGUỒN: https://rclone.org/commands/rclone_config_file/, 12/12/2026] [NGUỒN: https://rclone.org/commands/rclone_config_encryption/, 12/12/2026] Chạy trong đúng tài khoản của mount, dùng đúng binary và cấu hình. Nếu tác vụ có `--config` riêng, dùng lại đường dẫn đó cho các lệnh đọc cấu hình và remote. Chỉ giữ kết quả đã che tên riêng, đường dẫn nhạy cảm và định danh.

```powershell
rclone version
rclone mount --help
rclone config file
rclone config encryption check
```

[NGUỒN: https://rclone.org/rc/, 12/12/2026] [NGUỒN: https://rclone.org/commands/rclone_rc/, 12/12/2026] `--rc 127.0.0.1:5572` và `--rc 127.0.0.1:5573` là ký hiệu gốc. Cú pháp khởi chạy cần tách `--rc --rc-addr 127.0.0.1:5572` hoặc `--rc --rc-addr 127.0.0.1:5573`. Chỉ đọc RC sau khi xác nhận PID, địa chỉ và xác thực theo 4.2. Dùng ngữ cảnh đã cấp thông tin xác thực, không dán mật khẩu vào lệnh. Nếu bị từ chối, dừng và kiểm tra quyền.

```powershell
foreach ($port in 5572,5573) {
    $url = "http://127.0.0.1:$port/"
    rclone rc --url $url vfs/stats
    rclone rc --url $url vfs/queue
    rclone rc --url $url core/stats
}
```

[NGUỒN: https://rclone.org/commands/rclone_lsf/, 12/12/2026] Với đường dẫn thử đã xác nhận tồn tại, thay `THU_MUC_THU` rồi chạy `rclone lsf "onedrive:THU_MUC_THU"` hoặc `rclone lsf "emc-va:THU_MUC_THU"` để kiểm tra truy cập ngoài VFS. Lệnh liệt kê không chứng minh có quyền ghi. [NGUỒN: https://rclone.org/docs/, 12/12/2026] Chỉ bật `-vv` cho lượt thử cô lập, dùng log giới hạn quyền, xem và che thủ công trước khi chia sẻ. Không thu thập header, nội dung HTTP, token hay URL phiên tải lên.

### 2.2. Điều kiện bắt buộc cho mọi bước ghi, xóa, đổi cấu hình và khôi phục

1. **Sao lưu trước.** [BIẾT CHẮC] Đóng băng thay đổi, xác nhận tài khoản, ổ, chiều và phạm vi. Lưu bản độc lập ngoài cây mount/đồng bộ của dữ liệu hai phía, phiên bản cần giữ, cấu hình, binary, script và lịch. Mã hóa, giới hạn quyền, thử phục hồi sang vị trí khác và đối chiếu nội dung. Thiếu bản phục hồi được thì dừng.
2. **Bảo toàn tệp chưa tải lên.** Với tệp đang mở, lưu thêm bản đầy đủ ra ổ vật lý trước khi đóng. Ghi nhận hàng đợi và lỗi. Khi còn tệp bẩn (`dirty`), không xóa cache, đổi đường dẫn, hạ bản hay cưỡng bức dừng. Chỉ chụp cache và metadata ở trạng thái nhất quán. Không coi tệp sparse là bản sao hoàn chỉnh.
3. **Chạy thử không ghi.** Dùng `--dry-run` cho lệnh hỗ trợ. Với Explorer, mount, API, thay đổi cấu hình và script, trước hết mô phỏng bằng dữ liệu giả, chặn lệnh ghi và in kế hoạch đã che bí mật. Kiểm tra không có thay đổi. Sau đó mới thử ghi trên bản sao cô lập, tài khoản thử và tên duy nhất. Không dùng `--dry-run` của lệnh truyền để bảo vệ thao tác Explorer.
4. **Đối soát và hoàn tác.** Đọc độc lập từ cloud, so với bản chuẩn và kiểm tra phục hồi. Nếu lệch, ngừng ghi, giữ cả hai bản và bằng chứng, khôi phục vào tên mới rồi mới cho phép thay thế. Với tệp đã đổi trên cloud, xử lý như xung đột. Không đồng bộ ngược toàn cây để hoàn tác.

[NGUỒN: https://rclone.org/commands/rclone_mount/, 12/12/2026] Cache `full` có thể chứa tệp sparse chỉ có một phần dữ liệu. Khi khởi động lại với cùng tham số, rclone có thể tải tiếp các tệp đang chờ. Không mở đồng thời hai mount có vùng dữ liệu chồng lấn dùng chung cache. Trước khi phục hồi sau sự cố, kiểm tra thay đổi ở đích để tránh ghi đè tự động.

### 2.3. Phân biệt thao tác truyền và xóa

Các lệnh dưới đây chỉ để rà soát một kế hoạch độc lập khi cần. **Không thêm vào lịch mount.** Thay `NGUON` và `DICH` bằng hai thư mục thử không chồng lấn. Chỉ duyệt nếu danh sách khớp từng đường dẫn, bộ lọc và chiều mong muốn.

| Lệnh mô phỏng | Tác động khi chạy thật | Phục hồi nếu sai |
|---|---|---|
| `rclone copy "NGUON" "DICH" --dry-run -v` | Có thể ghi đè, giữ tệp dư ở đích | Phục hồi bản đích cũ |
| `rclone sync "NGUON" "DICH" --dry-run -v` | Làm đích giống nguồn, có thể xóa đích | Phục hồi cả tệp dư |
| `rclone move "NGUON" "DICH" --dry-run -v` | Di chuyển, nguồn có thể mất bản gốc | Phục hồi hai phía độc lập |

[NGUỒN: https://rclone.org/commands/rclone_copy/, 12/12/2026] [NGUỒN: https://rclone.org/commands/rclone_sync/, 12/12/2026] [NGUỒN: https://rclone.org/commands/rclone_move/, 12/12/2026] `--delete-before`, `--delete-during`, `--delete-after` thay đổi lúc xóa khi sync. `--delete-excluded` còn có thể xóa dữ liệu bị loại ở đích. Không thêm các cờ này vào quy trình hiện tại.

[NGUỒN: https://rclone.org/bisync/, 12/12/2026] `bisync` truyền thay đổi hai chiều, kể cả xóa. [TỪ FILE] `pairs.json = []` nên không khởi tạo cặp. Nếu sau này có cặp được duyệt, sao lưu hai đầu và trạng thái bisync, khóa lịch chạy chồng, mô phỏng `rclone bisync "PATH1" "PATH2" --resync --dry-run -v` cho lần khởi tạo. `--resync` mặc định ưu tiên Path1 khi trùng tên, có thể ghi đè bản mới hơn ở Path2. Tách hai bản xung đột trước, kiểm tra cả ca sửa/sửa và sửa/xóa. Bỏ `--resync` ở lượt thường, chạy thử lại với `--dry-run`. Nếu thiếu một đầu, mất trạng thái hoặc có xóa ngoài dự kiến, dừng lịch và phục hồi từng bên theo 2.2. Không tự chạy lại `--resync`.

## 3. Danh mục lỗi và rủi ro sau khi gộp

**11 hồ sơ từ 13 mã KN.** [TỪ FILE] Giữ mã gốc để tra cứu. Gộp theo cùng quy trình xử lý, không khẳng định chung nguyên nhân. P0 = bảo vệ dữ liệu/bí mật trước triển khai, P1 = khôi phục vận hành chính, P2 = tối ưu. Từng dòng dùng chung 2.1–2.2 và các bước chi tiết được dẫn ở cột giải pháp.

| ID | Tên ngắn | Triệu chứng | Điều kiện tái hiện | Môi trường | Nguyên nhân gốc (nhãn) | Cách chẩn đoán | Giải pháp từng bước | Kiểm tra | Hoàn tác | Ưu tiên |
|---|---|---|---|---|---|---|---|---|---|---|
| KN-13 | Xóa bản chưa tải | Có thể mất bản sửa cuối | Delete khi offline hoặc đang ghi | M | [GIẢ THUYẾT] `cache.Remove` loại bản duy nhất | So bản cache, cloud, hai thùng rác | 4.1 · Chặn, sao lưu, thử phục hồi | Khôi phục đúng byte | Giữ staging, phục hồi tên khác | P0 |
| KN-10 | Xác thực, giới hạn API | 75 lỗi token, 866 HTTP 5xx | Gia hạn, đổi quyền, tải đồng thời | MY | [chưa xác minh] Consent, token hoặc tải dịch vụ | Tách mã, host, `Retry-After` | 4.2, 4.6 · Bảo vệ, xác thực, giảm tải | Gia hạn và truyền lại | Thu hồi phiên thử, dùng cấu hình hợp lệ | P0 |
| KN-12 | Bỏ kiểm tra | Có thể bỏ sót bản hỏng | Lưu Office và tệp nhị phân | MX, MY | [TỪ FILE] Bật cả hai cờ bỏ kiểm tra | So byte ngoài VFS | 4.3 · Đo, thu hẹp ngoại lệ, xác minh | Phát hiện tệp rỗng sai | Cách ly, phục hồi bản chuẩn | P0 |
| KN-8 | Dừng cưỡng bức | Ngắt tải, có thể tồn phiên dở | Stop khi còn upload | M | [TỪ FILE] `Stop-Process -Force` | Đối chiếu PID, hàng đợi, đích | 4.4 · Chặn ghi, chờ, thoát | Không bỏ tệp chờ | Giữ cache, nối lại có kiểm soát | P0 |
| KN-6 | Lịch sử phiên bản | Lo tăng dung lượng, chưa có số đo | Ghi đè Office nhiều lần | MY, nếu SharePoint | [GIẢ THUYẾT] Ghi đè hoặc đặt mtime | Đếm phiên bản trước, sau | 4.10 · Đo, duyệt, thử riêng | Khôi phục phiên bản cũ | Phục hồi từ bản sao độc lập | P0 |
| KN-2 | Phiên tải mất | 1.171 lỗi phiên, 37 `itemNotFound` | Ngắt giữa chunk, đổi thư mục cha | MY | [GIẢ THUYẾT] Phiên mất hoặc ID cũ | Phân tách điểm phát sinh 404 | 4.5 · Đối soát, tra ID, tạo lại | Đúng byte, không ghi trùng | Dừng lượt, giữ bản gốc | P1 |
| KN-3 | Thử lại kéo dài | `tries=76`, 18 `423 LOCKED` | Khóa tệp hoặc lặp lỗi | MY | [GIẢ THUYẾT] WriteBack tái xếp lỗi kéo dài | Theo dõi id, tries, delay, uploading | 4.6 · Phân loại, tạm dừng, tiếp tục | Tệp khác vẫn truyền | Rút bản vá sau đối soát | P1 |
| KN-4 | Cache thiếu giới hạn | Nguy cơ đầy ổ vật lý | Tải lớn, mở lâu, mất mạng | M | [TỪ FILE] Chưa đặt trần dung lượng | Đo dung lượng thật và `outOfSpace` | 4.7 · Đo, tách cache, đặt hạn mức | Không mất tệp bẩn | Trả cấu hình sau xả | P1 |
| KN-5 + KN-7 | Báo khỏe sai | Thấy ổ, thiếu cảnh báo lỗi | Remote lỗi, cache vẫn đọc được | MX, MY | [TỪ FILE] Chỉ xét ổ, thiếu giám sát RC | So RC, mount và đọc từ xa | 4.7 · Đọc RC, thử độc lập, cảnh báo | Offline không hiện khỏe | Tắt probe, giữ giám sát đọc | P1 |
| KN-1 + KN-9 | Nhiều bộ điều khiển | Tự bật sau 4s, lặp rỗng 60s | Dừng supervisor, không có cặp | M | [TỪ FILE] Watchdog và lịch chạy riêng | Đối chiếu PID, lịch và `pairs.json` | 4.8 · Sao lưu, vô hiệu hóa, hợp nhất | Stop bền, không chạy rỗng | Bật lại một bộ đã kiểm tra | P1 |
| KN-11 | Sai dấu tiếng Việt | Khó đọc và tìm log | Mở log bằng trình đọc cũ | M, PowerShell 5.1 | [GIẢ THUYẾT] Đọc UTF-8 theo ANSI | So cùng byte với `-Encoding UTF8` | 4.9 · Sửa đọc trước, thử BOM | Đúng dấu sau rotate | Tắt BOM, giữ log cũ | P2 |

P0 của KN-6 và KN-10 áp dụng cho **nguy cơ do phương án triển khai** xóa lịch sử hoặc lộ thông tin xác thực. [chưa xác minh] Chưa có bằng chứng hai sự cố này đã xảy ra. Tối ưu dung lượng và hiệu năng thực hiện sau.

## 4. Phương án xử lý và nghiệm thu từng nhóm

### 4.1. KN-13 · Giữ được bản cuối trước khi xóa

[TỪ FILE] Cách A dự kiến thêm `--vfs-recycle-bin` tại [`vfs/file.go`](vfs/file.go), [`vfs/vfscache/cache.go`](vfs/vfscache/cache.go), [`vfs/vfscommon/options.go`](vfs/vfscommon/options.go). [GIẢ THUYẾT] `cmd/cmount` chuyển `Unlink`/`Rmdir` xuống VFS. Với tệp, cần lần dấu `File.Remove`, `wasWriting == true`, `f.o == nil` và `cache.Remove`. Kiểm tra riêng tệp sửa đã có bản cũ trên cloud và thư mục. Không suy từ xử lý tệp sang `Rmdir` hoặc khẳng định mọi Delete đều bỏ qua `$Recycle.Bin`.

[NGUỒN: https://learn.microsoft.com/en-us/graph/api/driveitem-delete?view=graph-rest-1.0, 12/12/2026] [NGUỒN: https://rclone.org/onedrive/, 12/12/2026] Xóa chuẩn đưa đối tượng đã có trên dịch vụ vào thùng rác. `--onedrive-hard-delete` cho phép xóa vĩnh viễn. Khóa `hard_delete = false` trong `mounts.json`, kiểm tra cả cấu hình thực tế và đối số lúc khởi động. Bản sửa chỉ có ở local không được bảo vệ bằng thùng rác cloud.

1. **Trước bản vá**, không dùng Delete trên tệp đang chờ. Theo 2.2, lưu bản độc lập và thử khôi phục. Mô phỏng quyết định xóa với bốn trạng thái dưới đây, không gọi API ghi.
2. **Trong bản vá**, ngăn ghi và đổi tên đồng thời theo từng tệp, đồng bộ với WriteBack, kiểm tra phiên bản hiện hành. Không giữ khóa gây chờ vòng khi gọi Shell hoặc mạng. Với bản đầy đủ, sao chép ra staging riêng trên ổ vật lý, giữ tên gốc trong thư mục duy nhất, ghi ánh xạ đường dẫn, đối chiếu byte rồi mới cho phép xử lý tiếp. Không gọi ngược vào chính `cmount`. Không di chuyển bản cache duy nhất.
3. **Chỉ thao tác trên bản phụ.** [NGUỒN: https://learn.microsoft.com/en-us/windows/win32/api/shellapi/nf-shellapi-shfileoperationw, 12/12/2026] [NGUỒN: https://learn.microsoft.com/en-us/windows/win32/api/shellapi/ns-shellapi-shfileopstructw, 12/12/2026] Nếu dùng `SHFileOperationW`, truyền đường dẫn local tuyệt đối. Ký hiệu gốc `FO_DELETE | FOF_ALLOWUNDO | FOF_NOCONFIRMATION | FOF_SILENT` phải tách `FO_DELETE` vào `wFunc` và ba cờ còn lại vào `fFlags`. Kiểm tra cả mã trả về và `fAnyOperationsAborted`. `FOF_ALLOWUNDO` không bảo đảm phục hồi. Nếu không xác nhận được bản giữ lại, chặn xóa. Microsoft khuyến nghị `IFileOperation` cho triển khai mới.
4. **Đối soát hai phía.** Chỉ gọi `f.o.Remove` khi đúng đối tượng, đúng phiên bản và cho phép xóa. Nếu cloud thất bại hoặc không rõ kết quả, giữ bản cứu hộ, tra lại đích trước khi thử tiếp. Chỉ cho dọn cache sau khi đã bảo toàn bản cần giữ và ngăn upload cũ tái tạo tệp. Không xóa đệ quy nếu còn mục chưa kiểm tra.

| Trạng thái thử | Hành động dự kiến | Điều kiện đạt |
|---|---|---|
| Tệp mới, `f.o == nil` | Giữ bản local, không gọi xóa cloud | Khôi phục đúng nội dung mới |
| Đã sửa, `f.o != nil` | Giữ bản sửa riêng, kiểm tra bản cloud | Phân biệt được hai phiên bản |
| Sparse thiếu vùng, đang ghi, hết chỗ | Chặn, không tự tải tệp lớn | Cache và cloud còn nguyên |
| Chỉ có trên cloud, sạch | Theo D1, kiểm tra thùng rác dịch vụ | Phục hồi được, không hứa bản Windows |

**Kiểm tra và hoàn tác.** Thử Delete, Shift+Delete, xóa thư mục, trùng tên, mất mạng, hủy Shell, tắt thùng rác, sự cố giữa hai bước và phục hồi qua nút Tray. Dùng tệp mẫu đã sao lưu. Khi lỗi, tắt nhánh xóa mới, giữ chặn xóa tệp bẩn, phục hồi staging hoặc thùng rác sang tên mới rồi so nội dung. [cần bổ sung] B4, D1.

### 4.2. KN-10 · Bảo vệ RC, cấu hình và đăng nhập Microsoft

**Cô lập trước khi thay OAuth.** [NGUỒN: https://rclone.org/rc/, 12/12/2026] RC có thể đọc cấu hình, ghi tệp và dừng tiến trình. Loopback vẫn nhận yêu cầu từ tiến trình cục bộ. [chưa xác minh] Chưa biết hai cổng đang có xác thực hay không (B3).

1. Kiểm kê quyền đọc `rclone.conf`, log, cache, staging, `backup_legacy/` và định nghĩa tác vụ. Chỉ cấp tài khoản chạy quyền cần thiết, kể cả cập nhật token. Không lưu mật khẩu, token hay URL có chữ ký trong `mounts.json`, đối số, lịch, ảnh chụp, HTML hoặc log. Che `Authorization`, cookie, `uploadUrl`, mã OAuth và dữ liệu nhạy cảm trong `lastError` trước khi ghi.
2. [NGUỒN: https://rclone.org/docs/, 12/12/2026] [NGUỒN: https://rclone.org/commands/rclone_config_encryption/, 12/12/2026] Mô phỏng đổi cấu hình trên bản sao theo 2.2. Dùng `rclone config encryption set` tương tác trên bản thử, kiểm tra bằng `rclone config encryption check`. Thử khởi động không người trực với cơ chế cấp mật khẩu được duyệt, chẳng hạn `--password-command` gọi trình lấy bí mật được bảo vệ. Không ghi mật khẩu vào câu lệnh. Thử lưu token mới và mở lại sau đăng nhập Windows. Không chuyển thật nếu không giải mã được.
3. Chỉ bind RC và Dashboard vào `127.0.0.1`, yêu cầu xác thực riêng, ví dụ `--rc-htpasswd` với tệp được bảo vệ. Không dùng `--rc-no-auth`. Dashboard kiểm tra phiên, Origin và chống giả mạo yêu cầu, chỉ cho thao tác định sẵn theo ổ. Không chuyển tiếp RC tùy ý ra trình duyệt. Thử yêu cầu không đăng nhập phải bị từ chối tại chức năng được bảo vệ. Kiểm tra thao tác hợp lệ sau nâng phiên bản.
4. **Nếu lộ bí mật**, cô lập giao diện, thu hồi hoặc thay thông tin bị lộ, rà bản sao/log và xác thực lại theo quy trình của đơn vị. Khi hoàn tác, dùng cấu hình an toàn còn hiệu lực. Không nạp lại token đã thu hồi hoặc hạ yêu cầu xác thực để phục hồi dịch vụ.

**Chọn luồng đăng nhập theo từng remote.** [NGUỒN: https://learn.microsoft.com/en-us/entra/identity-platform/reference-error-codes, 12/12/2026] [NGUỒN: https://learn.microsoft.com/en-us/entra/identity/enterprise-apps/configure-user-consent, 12/12/2026] `AADSTS65001` báo thiếu đồng thuận người dùng hoặc quản trị viên. `AADSTS90094` yêu cầu quản trị viên. Khi gặp `"Need admin approval"`, dừng ở `NEEDS_AUTH`, chuyển yêu cầu cho IT. Mục tiêu không cần Admin M365 phụ thuộc chính sách tenant, độc lập với quyền chạy tác vụ Windows.

- **Luồng đang được phép.** [NGUỒN: https://rclone.org/onedrive/, 12/12/2026] [NGUỒN: https://rclone.org/commands/rclone_config_reconnect/, 12/12/2026] Với remote OAuth, thử đọc, gia hạn, mở lại cấu hình và xác nhận đúng tài khoản/thư viện. Khi phải đăng nhập lại, dùng `rclone config reconnect onedrive:` hoặc `rclone config reconnect emc-va:` trên đúng bản cấu hình đã sao lưu, từng ổ một. Đây là lệnh thay đổi cấu hình. Kiểm tra tiến trình còn lại không ghi đè token mới. Không dùng reconnect thay cho cấp quyền.
- **Chế độ 1 ưu tiên trong thiết kế.** [TỪ FILE] Public App Registration, Multitenant, `http://localhost:53682/`, `Allow public client flows`, `Files.Read Files.ReadWrite offline_access`, không secret. [NGUỒN: https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-auth-code-flow, 12/12/2026] PKCE dùng thử thách S256, xác minh callback, state và mã kiểm chứng. `offline_access` yêu cầu khả năng nhận `refresh_token`, không bảo đảm phiên luôn hợp lệ. [NGUỒN: https://rclone.org/onedrive/, 12/12/2026] Rclone đã có `access_scopes` và `--onedrive-access-scopes`. Tìm site SharePoint cần `Sites.Read.All`. Thử truy cập đúng drive và gia hạn trước khi bỏ `Files.Read.All`, `Files.ReadWrite.All`, `Sites.Read.All`. Hướng dẫn Client ID riêng dạng Web có secret khác với public client đề xuất.
- **Phạm vi bản vá.** [TỪ FILE] Đề xuất `minimal_scopes`, `makeOauthConfig(ctx, opt)` trong `Config()` thay `oauthConfig` toàn cục, `UsePKCE = true`, `AuthStyle = oauth2.AuthStyleInParams` khi `client_id != ""` và `client_secret == ""`, cùng `ScopedTokenSource.Token` khi `ClientSecret == ""` tại [`lib/oauthutil/oauthutil.go`](lib/oauthutil/oauthutil.go). [chưa xác minh] Điều kiện thiếu secret chưa chứng minh loại ứng dụng. Xác nhận đăng ký public client, redirect và tenant. Thử luồng hiện có trước khi vá, kiểm thử riêng Graph, token host SharePoint và hồi quy backend khác. Không áp dụng toàn cục chỉ vì secret rỗng.
- **Chế độ 2 dự phòng có điều kiện.** [TỪ FILE] Thiết kế gốc dự kiến Wizard một bước qua DevTools Console, ánh xạ `.driveUrl` / `.driveUrlV21` và `.driveAccessToken` / `.driveAccessTokenV21` vào `rclone.conf`, rồi khởi động lại mount. [NGUỒN: https://rclone.org/onedrive/, 12/12/2026] `tenant_url` và `tenant_api_version` phục vụ trường hợp phù hợp với token phiên có hạn, không tự gia hạn như OAuth. Không dùng để vượt chính sách. Không yêu cầu người dùng dán token vào Dashboard. Chỉ kiểm thử parser bằng mẫu giả cho đến khi có D2 và quy trình bảo mật được IT phê duyệt. Hết hạn thì báo Tray, chuyển `NEEDS_AUTH`, giữ cache.

[NGUỒN: https://devblogs.microsoft.com/microsoft365dev/pre-authenticated-tempauth-urls-are-retiring-move-to-microsoft-entra-id-tokens-before-april-1-2027/, 12/12/2026] [NGUỒN: https://rclone.org/changelog/, 12/12/2026] Mốc **01/04/2027** là lúc bắt đầu ngừng URL xác thực sẵn `tempauth`. OneDrive for Business/SharePoint cần rclone từ v1.76. Bản `v1.76.1` nêu trong file đạt mốc phiên bản. Đây không phải hạn chặn Client ID chung. OneDrive Personal không thuộc thay đổi này theo tài liệu rclone. Kiểm tra riêng trường hợp `client_credentials` dùng client secret, tải xuống, tải chia đoạn và sao chép phía dịch vụ. Không coi Client ID riêng là bảo đảm hết giới hạn API.

**Đạt khi** đăng nhập, gia hạn, hết hạn, thu hồi quyền và từ chối consent đều dẫn đến trạng thái đúng trên từng ổ. **Hoàn tác** bằng cách tắt Wizard/bản vá, phục hồi luồng được duyệt, xác nhận lại danh tính và đối soát tệp chờ trước khi ghi tiếp. [cần bổ sung] B1, B3, D2.

### 4.3. KN-12 · Kiểm chứng sau upload

[NGUỒN: https://rclone.org/docs/, 12/12/2026] `--ignore-size` bỏ so kích thước khi so sánh và sau truyền. `--ignore-checksum` bỏ kiểm tra checksum sau truyền. [NGUỒN: https://rclone.org/onedrive/, 12/12/2026] SharePoint có thể sửa tệp Office làm đổi kích thước/hash. Không mặc định cả X: và Y: đều cần hai cờ. OneDrive hỗ trợ QuickXorHash và mtime chính xác đến giây.

1. Theo 2.2, lập bộ mẫu gồm tệp rỗng hợp lệ, tệp khác rỗng, Office, nhị phân cùng kích thước khác nội dung, tệp lớn và nhiều tệp nhỏ. Mô phỏng rồi thử từng ổ không bỏ kiểm tra, sau đó bật riêng từng ngoại lệ để xác định trường hợp tái hiện. Không đổi cờ trên mount đang có dữ liệu chờ.
2. [NGUỒN: https://rclone.org/commands/rclone_check/, 12/12/2026] Đối chiếu ngoài VFS, ví dụ `rclone check "BAN_CHUAN" "emc-va:THU_MUC_THU" --download` với hai thư mục mẫu tương ứng. Kiểm tra mã thoát, khác biệt từng tệp, kích thước, mtime và hash chung nếu có. Tải đối chiếu tiêu tốn băng thông. Với Office thay đổi hợp lệ, giữ cả hai bản, so nội dung và mở thử. Không tự chấp nhận mọi chênh lệch hoặc ghi đè lại vô hạn.
3. [TỪ FILE] Trong `uploadMultipart` và `uploadSinglepart`, kiểm tra `info != nil && info.ID != ""` và `src.Size() > 0 && info.Size == 0`. Nếu thiếu thông tin, kích thước chưa biết hoặc kết quả bất thường, đọc lại metadata và nội dung đích trước khi thử lại. Chỉ dùng `fserrors.RetryError` khi xác định thử lại an toàn. Có ID không chứng minh đủ byte.
4. [NGUỒN: https://learn.microsoft.com/en-us/graph/onedrive-addressing-driveitems, 12/12/2026] [NGUỒN: https://rclone.org/onedrive/, 12/12/2026] Thử tên tiếng Việt, Unicode tổ hợp, cặp chỉ khác hoa/thường, ký tự bị thay thế, dấu chấm/khoảng trắng cuối tên, đường dẫn dài và đổi tên qua lại. Mô phỏng va chạm trước khi tạo. Dừng nếu hai tên ánh xạ cùng đích hoặc không đọc lại được tên ban đầu.

**Đạt khi** phát hiện bản 0 byte sai, tệp cùng cỡ khác nội dung và xung đột cloud chỉnh sửa đồng thời. **Hoàn tác** bằng cách ngừng ghi phạm vi lỗi, giữ bản chuẩn, khôi phục dưới tên mới và trả bộ cờ đã xác minh. [cần bổ sung] D3.

### 4.4. KN-8 · Dừng có kiểm soát

[NGUỒN: https://rclone.org/rc/, 12/12/2026] `core/quit` kết thúc tiến trình. Không dùng nó thay phép kiểm tra xả hàng đợi. [NGUỒN: https://learn.microsoft.com/en-us/windows/win32/shutdown/wm-queryendsession, 12/12/2026] `WM_QUERYENDSESSION` cần được phản hồi ngay. [TỪ FILE] Mốc 60s là ngân sách đề xuất cho Stop chủ động, không phải thời gian Windows bảo đảm cấp.

1. Mô phỏng Stop khi còn handle, tệp chờ, tệp pause hoặc RC mất kết nối. Đặt ý định dừng trước để watchdog không tái khởi động. Yêu cầu lưu bản riêng, đóng ứng dụng và ngừng ghi mới.
2. Khi Stop chủ động, theo dõi `vfs/queue`, `diskCache.uploadsQueued`, `uploadsInProgress`, `erroredFiles`, `outOfSpace`, tệp đang dùng và tệp bẩn. Chỉ gửi `core/quit` tới đúng PID qua RC của ổ khi không còn ghi, chờ, lỗi chưa xử lý hay mục pause, dữ liệu đã đối soát. Xác nhận ổ được tháo và PID kết thúc.
3. Hết 60s hoặc thiếu dữ liệu quan sát thì báo chưa xả, giữ tiến trình nếu còn có thể, không `Stop-Process -Force`. Khi Windows kết thúc phiên, không chờ đồng bộ trong callback. Giữ thông tin phục hồi từ trước và đối soát ở lần khởi động sau. [GIẢ THUYẾT] Phiên upload bỏ dở cần đối chiếu thời điểm dừng và trạng thái phiên, không suy từ PID đã thoát.

**Kiểm tra** Stop khi offline, tệp mở chưa vào queue, gián đoạn lúc ghi và đăng nhập lại. **Hoàn tác** bằng cách hủy Stop nếu còn chạy hoặc phục hồi đúng cấu hình/cache ban đầu theo 2.2. Không khởi động hai tiến trình cùng cache.

### 4.5. KN-2 · Phân biệt mất phiên với không tìm thấy đối tượng

[NGUỒN: https://learn.microsoft.com/en-us/graph/api/driveitem-createuploadsession?view=graph-rest-1.0, 12/12/2026] Phiên còn hợp lệ có thể truy vấn `nextExpectedRanges`. HTTP 404 trên URL phiên tải tiếp yêu cầu bắt đầu lại. [NGUỒN: https://rclone.org/onedrive/, 12/12/2026] SharePoint cũng có thể báo không tìm thấy khi thay thế hoặc xóa tệp. Không quy mọi `itemNotFound` cho `dirCache`.

[GIẢ THUYẾT] Tại [`backend/onedrive/onedrive.go`](backend/onedrive/onedrive.go), `uploadFragment` trả `fserrors.NoLowLevelRetryError` khi gặp 404. Theo dõi riêng `getPosition`, `operations.Copy` và WriteBack bằng mock. Kiểm tra hàm nào thực sự kết thúc lượt và tầng nào gọi lại. Chưa xác nhận bản chạy có cùng mã với repo.

1. Theo 2.2, giả lập lỗi khi tạo phiên, giữa chunk, lúc truy vấn và sau khi gửi chunk cuối. Log đã che chỉ giữ giai đoạn, mã HTTP, mã Graph, thời điểm, lần thử và ID tương quan nội bộ.
2. **Tạo phiên thất bại** với `itemNotFound` thì đọc lại cha, drive, quyền và đường dẫn. Chỉ khi chứng minh ID đã cũ mới thử `o.fs.dirCache.FlushDir(path.Dir(o.remote))` rồi tra lại ID và gọi lại một lần. Không tự tạo lại thư mục đã bị người khác xóa.
3. **Phiên đang truyền** bị ngắt thì hỏi trạng thái, tiếp tục theo vùng thiếu nếu hợp lệ. Với 404 ở `uploadFragment` hoặc `getPosition`, dùng `errUploadSessionExpired` dự kiến. Nếu có thể đã ghi xong, đối chiếu đích trước. Khi kết quả không rõ, dừng để tránh trùng phiên bản.
4. **Chỉ phát lại nguồn bất biến.** Hủy phiên cũ nếu còn hiệu lực và đúng phiên. Tua `io.Seeker` về byte 0 hoặc mở lại nguồn sau kiểm tra kiểu, khả năng đọc và tính nhất quán. [TỪ FILE] `fs.UnWrapObjectInfo(src).(fs.Object)` là hướng gốc, không ép kiểu thiếu kiểm tra. Nguồn thay đổi hoặc không mở lại được thì dừng và giữ dữ liệu.
5. [TỪ FILE] `maxUploadSessionAttempts = 3`. Đề xuất đếm cả phiên đầu trong `uploadMultipart`, kể cả lượt tạo lại do ID cũ, tránh nhân ngân sách với vòng ngoài (D4). Khi hết ngân sách, dùng `fserrors.NoRetryError(err)` theo hợp đồng đã kiểm thử và chuyển sang 4.6. Không giả định lỗi này tự chặn mọi tầng.

**Đạt khi** phiên còn sống không bị gửi lại từ đầu, phiên chết được tạo lại có giới hạn, không sinh bản trùng sau mất phản hồi cuối. **Hoàn tác** bằng cách dừng thử lại, giữ nguồn, đối chiếu bản đích, rút bản vá sau khi bảo toàn tệp chờ.

### 4.6. KN-3 và KN-10 · Thử lại có giới hạn

[NGUỒN: https://learn.microsoft.com/en-us/graph/errors, 12/12/2026] [NGUỒN: https://learn.microsoft.com/en-us/graph/throttling, 12/12/2026] [NGUỒN: https://learn.microsoft.com/en-us/sharepoint/dev/general-development/how-to-avoid-getting-throttled-or-blocked-in-sharepoint-online, 12/12/2026] Phân biệt lỗi quyền, khóa, hạn mức và dịch vụ. 866 lỗi HTTP 5xx chưa đủ để kết luận bị throttle hoặc do Client ID chung. Khi nhận `Retry-After`, không thử sớm hơn. Nếu không có chỉ dẫn và lỗi tạm thời, tăng dần khoảng chờ có độ lệch ngẫu nhiên trong ngân sách. Hạn mức thực tế theo tenant và thao tác [cần bổ sung] B5.

| Dấu hiệu | Xác minh trước | Xử lý đề xuất trong `shouldRetry` và UI |
|---|---|---|
| 400, tên hoặc đường dẫn | Đọc mã chi tiết, kiểm tra tên | Dừng khi yêu cầu sai, sửa rồi thử |
| 401 | Token, host, thời hạn | Gia hạn hợp lệ, thất bại thì `NEEDS_AUTH` |
| 403 | Quyền, consent, license, chính sách | Báo thiếu quyền, tránh vòng đăng nhập |
| 404 | URL phiên hay đối tượng | Theo 4.5 |
| 409, thay đổi đồng thời | Tồn tại bản khác ở đích | Giữ hai bản, chờ xử lý |
| 423 `resourceLocked` | Xác định khóa và người đang sửa | Chờ mở khóa, không ghi đè |
| 429, 503 | `Retry-After`, thao tác, tải tổng hai ổ | Giảm tốc, chờ và thử có giới hạn |
| 5xx khác, mất mạng | Xác minh trạng thái lần ghi cuối | Chỉ lặp khi an toàn |
| 507 | Hạn mức lưu trữ | Dừng ghi, báo người quản lý |

[TỪ FILE] Với `HTTP 400`, `HTTP 401/403` và `HTTP 423`, giữ các dấu hiệu `invalidRequest`, `nameAlreadyExists`, `invalidChars`, `pathIsTooLong`, `expired_token`, `Unable to initialize RPS` để dựng ca thử. [chưa xác minh] Không gắn cứng tất cả vào một mã HTTP hay `fserrors.NoRetryError` chỉ dựa trên chuỗi. Thu thập cặp mã thực tế ở B2.

[GIẢ THUYẾT] `WriteBack.upload()` trong [`vfs/vfscache/writeback/writeback.go`](vfs/vfscache/writeback/writeback.go) đưa mục lỗi về min-heap. [TỪ FILE] Mô tả gốc ghi tối đa 5 phút, giữ slot `--transfers` và lặp vô hạn. [NGUỒN: https://rclone.org/commands/rclone_mount/, 12/12/2026] Tài liệu mount mô tả khoảng chờ tăng tới 1 phút cho `writes`, `full` kế thừa. [NGUỒN: https://rclone.org/rc/, 12/12/2026] Đo `id`, `tries`, `delay`, `expiry`, `uploading` cùng tiến độ tệp tốt. Không kết luận mục đang chờ luôn chiếm slot hoặc `tries=76` chứng minh vô hạn.

1. [TỪ FILE] Tại [`vfs/vfscommon/options.go`](vfs/vfscommon/options.go) đề xuất `--vfs-write-back-max-tries` mặc định `0`, thử `10` trong `mounts.json`. Khi tắt tính năng, giữ hành vi cũ, kể cả với lỗi fatal/no-retry. Xác minh tương thích CLI/RC.
2. Khi bật, kiểm tra `fserrors.IsNoRetryError(err)`, `fserrors.IsFatalError(err)` hoặc `WriteBackMaxTries > 0 && tries >= WriteBackMaxTries`. Đặt `paused = true`, ngừng tự xếp lại mục lỗi, giải phóng tài nguyên lượt truyền, giữ tệp bẩn và thông tin phục hồi qua khởi động lại. Không để mục pause biến mất khỏi thống kê hoặc bị dọn.
3. [TỪ FILE] Mở rộng `writeBackItem` và `vfs/queue` tại [`vfs/rc.go`](vfs/rc.go) với `lastError` (string đã che), `errorKind` (`transient`, `auth`, `locked`, `permanent`), `paused` (bool). Bản cũ thiếu trường phải hiển thị chưa rõ. `vfs/queue-set-expiry` hiện chỉnh thời điểm đủ điều kiện, không dừng upload đang chạy. Cần thử mở rộng `SetExpiry` để đưa mục đã rời heap trở lại đúng một lần.
4. Khi `Add(..., modified=true, ...)` hoặc bấm “Thử lại”, xác nhận thế hệ tệp, quyền và đích trước khi bỏ pause. Bỏ qua ID cũ, không tự lặp khi nguyên nhân chưa được xử lý.

**Kiểm tra** mô phỏng từng hàng, hết ngân sách, restart, bấm hai lần, sửa khi pause, lỗi xen tệp tốt. **Hoàn tác** sau khi phục hồi/đối soát mục pause, xác nhận cache tương thích rồi trả bản cũ. Không hạ bản để tự gửi lại hàng loạt.

### 4.7. KN-4, KN-5, KN-7 · Cache và sức khỏe từng ổ

[NGUỒN: https://rclone.org/commands/rclone_mount/, 12/12/2026] Mặc định `--vfs-cache-max-size` tắt, `--vfs-cache-max-age` là 1h và `--vfs-cache-poll-interval` là 1m. Thiếu cờ không chứng minh `cleaner` ngừng chạy. Kiểm tra `purgeOverQuota()` / `purgeClean()` trong `vfs/vfscache/cache.go` bằng cache thử. Tệp mở và quãng giữa hai lượt dọn có thể làm vượt trần. Mức 72h gốc giữ cache lâu hơn mặc định.

1. Đo dung lượng vật lý, tệp mở, lượng ghi offline, hai cache cộng lại và chỗ cho staging. Chỉ tách `--cache-dir` sau 2.2 và 4.4. Giả lập gần đầy bằng quota thử, không làm đầy ổ hệ thống. Nếu thiếu chỗ, ngừng nhận ghi mới, cảnh báo, không tự xóa cache bẩn.
2. [TỪ FILE] `Test-Path "X:\"` chỉ là một tín hiệu. Mỗi ổ phải khớp PID, RC, đường dẫn, kết quả đọc ngoài VFS và tiến độ hàng đợi. Mất RC hoặc không rõ dữ liệu thì không báo `HEALTHY`. `vfs/refresh` và `vfs/forget` phục vụ cache thư mục, không chứng minh đã tải lên.
3. [TỪ FILE] Probe gốc mỗi 5 phút, timeout 20s/bước, ghi 1 KB vào `<Drive>:\.rclone-health\probe.tmp`, đọc so byte rồi xóa. Đề xuất mặc định chỉ đọc. Nếu duyệt ghi, mô phỏng trước rồi dùng thư mục thử riêng và tên duy nhất theo lượt. Đóng tệp, chờ upload, đọc từ remote độc lập, kiểm tra byte và danh tính trước khi chỉ xóa tệp vừa tạo. Nếu timeout, không xóa mù, không tạo probe chồng, báo chưa xác định.
4. [TỪ FILE] Trạng thái `STOPPED → STARTING → HEALTHY ⇄ DEGRADED → FAILED → BACKOFF` với `30s → 60s → ... → 600s`, thêm `NEEDS_AUTH` và `STOPPING`. Khi hết backoff, kiểm tra chủ sở hữu và điều kiện phục hồi trước `STARTING`. Khóa một tệp không khởi động lại cả hai ổ. Chỉ xác nhận khỏe sau khi hết lỗi tồn và kiểm tra lại thành công. Phân biệt “đọc được” với “đã xác minh ghi”.

**Kiểm tra** giả lập ngắt mạng khi cache còn đọc được, token lỗi, RC mất, đầy cache, probe trùng tên. **Hoàn tác** tắt probe, kiểm kê phần dư, giữ giám sát chỉ đọc. Chỉ trả đường dẫn cache cũ khi cả hai cache đã đối soát. [cần bổ sung] B4, B5.

### 4.8. KN-1, KN-9 · Chỉ một chủ thể quản lý

1. [TỪ FILE] Liệt kê 8 `.ps1`, 3 `.bat`, `rclone_bisync.vbs`, 6 mục auto-start, PID cha/con, quyền, đối số và cách khôi phục. Ghi rõ mục nào tạo watchdog, supervisor và vòng 60s. Không suy từng tệp tương ứng một lịch.
2. Mô phỏng `deploy-windows.ps1 -DryRun` sau khi kiểm tra mã script thực sự chặn thay đổi. Sao lưu `backup_legacy/` và xuất định nghĩa tác vụ an toàn. Với `pairs.json = []` và `D:\Bisync` rỗng, vô hiệu hóa vòng lặp, không xóa dữ liệu hay lịch gốc. Ngăn watchdog khởi động lại trước khi dừng supervisor theo 4.4.
3. Chạy thử trình quản lý thủ công cho một ổ đã được phép thử. Dùng Win32 Mutex, kiểm tra cổng và ký tự ổ trước khi nhận quyền điều khiển. Khi cả hai ổ đạt, đăng ký duy nhất một tác vụ đăng nhập non-elevated trong đúng phiên người dùng. Tôn trọng `"enabled"` và Stop riêng từng ổ.

**Đạt khi** qua mốc 4s, 60s và lần đăng nhập lại không có tiến trình trùng hoặc bisync rỗng. Tắt X: không làm Y: gián đoạn. **Hoàn tác** tắt tác vụ mới, dừng êm, phục hồi một cơ chế cũ đã kiểm tra từ bản sao. Không bật đồng loạt sáu mục.

### 4.9. KN-11 · Đọc log tiếng Việt

[NGUỒN: https://learn.microsoft.com/en-us/powershell/module/microsoft.powershell.management/get-content?view=powershell-5.1, 12/12/2026] Đối chiếu cùng tệp bằng `Get-Content -LiteralPath '.\rclone_emcva_mount.log' -Encoding UTF8` trong thư mục log và trình xem UTF-8. Nếu đúng, sửa cách đọc. Nếu vẫn sai, kiểm tra byte gốc và bước tạo log. [chưa xác minh] Xác định phiên bản Notepad trước khi quy lỗi chung cho Windows.

[TỪ FILE] Chỉ khi cần mới thử `--log-file-utf8-bom` ở [`fs/log/log.go`](fs/log/log.go) trên log giả. Ghi một lần `0xEF 0xBB 0xBF` ở đầu log mới hoặc sau rotate trên Windows. Không sửa log cũ. Kiểm tra append, rotate, tìm kiếm và parser. Nếu lỗi, tắt tùy chọn, dùng trình đọc UTF-8 và giữ nguyên bằng chứng.

### 4.10. KN-6 · Bảo toàn lịch sử SharePoint

[NGUỒN: https://rclone.org/onedrive/, 12/12/2026] **Cảnh báo mất dữ liệu.** `--onedrive-no-versions` (`NoVersions`) loại các phiên bản cũ, chỉ giữ bản cuối sau khi tải lên hoặc đặt thời gian sửa đổi. `hard_delete = false` không phải biện pháp bảo vệ lịch sử này.

1. Đọc chính sách lưu giữ và số phiên bản trước/sau các lần lưu mẫu. Đo dung lượng, không coi việc chưa bật cờ là lỗi.
2. Theo 2.2, lập danh sách phiên bản sẽ mất mà không thực thi. Đề xuất giữ lịch sử theo chính sách hiện hành. Chỉ thử loại phiên bản trong thư viện cô lập sau khi có quyết định và bản sao từng phiên bản đã thử phục hồi.
3. **Kiểm tra** ghi đè, đặt mtime và khôi phục bản trước. **Hoàn tác** bằng cách bỏ cờ và phục hồi từ bản sao độc lập. Bỏ cờ không tái tạo lịch sử đã xóa. Nếu không phục hồi được lịch sử theo yêu cầu, không triển khai. [cần bổ sung] B4.

## 5. Kiến trúc đích và danh mục cải tiến

### 5.1. Phân lớp và trách nhiệm

[TỪ FILE] Giữ sơ đồ phương án gốc. `rclone.exe` và `rclone-winmgr.exe` là hai binary riêng. Trình quản lý dùng Go thuần `CGO_ENABLED=0`, không thêm dependency ngoài vào `go.mod`. PKCE/BOM trong L1 là đề xuất có điều kiện theo 4.2 và 4.9.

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

| Module dự kiến [TỪ FILE] | Chức năng | Nghiệm thu |
|---|---|---|
| `cmd/winmgr/config.go`, `mounts.example.json` | `mounts.json` quản lý vận hành, không giữ bí mật | 4.2, 4.8 |
| `cmd/winmgr/rcclient.go` | RC riêng từng PID, kiểm tra năng lực | 2.1, 4.6 |
| `cmd/winmgr/health.go` | Probe, độ trễ và hàng đợi | 4.7 |
| `cmd/winmgr/manager.go` | Trạng thái, Stop, `bench-refresh` | 4.4, 4.7, 5.2 |
| `cmd/winmgr/auth_browser.go` | Browser Auth Wizard và cập nhật `rclone.conf` | 4.2 |
| `cmd/winmgr/tray_windows.go`, `webui.go`, `main.go` | Mutex, Tray, Balloon Alert, Dashboard nội bộ | 4.1, 4.6–4.8 |
| `cmd/winmgr/scripts/deploy-windows.ps1` | Sao lưu, chuyển lịch và phục hồi | 4.8, 6 |

### 5.2. Bộ cờ cần thử theo từng ổ

[TỪ FILE] Các trị số là ứng viên ban đầu, không phải lệnh chạy ngay. [NGUỒN: https://rclone.org/flags/, 12/12/2026] [NGUỒN: https://rclone.org/commands/rclone_mount/, 12/12/2026] Đối chiếu trợ giúp của từng binary, loại cờ chưa hỗ trợ trước khi khởi động. Nếu thiếu tính năng bảo vệ bắt buộc, chặn triển khai ổ đó.

| Nhóm | Tham số gốc | Cách duyệt |
|---|---|---|
| Cache | `--vfs-cache-mode full`, `--cache-dir` riêng | Đo chỗ trống và khả năng phục hồi |
| Dung lượng | `--vfs-cache-max-size 20G`, `--vfs-cache-max-age 72h` | Thử riêng mỗi ổ theo 4.7 |
| Lịch cache | `--vfs-cache-poll-interval 1m`, `--vfs-write-back 5s` | Đo từ đóng tệp đến xác nhận cloud |
| Mạng | `--tpslimit 10`, `--tpslimit-burst 20`, `--contimeout 30s` | Đo tổng hai tiến trình, không coi là quota |
| Đọc | `--vfs-read-chunk-size 32M`, `--vfs-read-chunk-size-limit 1G` | Đo tải xuống, tách khỏi chunk upload |
| Log | `--log-file-max-size 10M`, `--log-file-max-backups 3` | Dùng `--log-file` riêng, kiểm tra rotate |
| Mức log | `--log-level WARNING` | Đề xuất `--log-level NOTICE` theo danh sách công bố |
| Ngoại lệ | `--ignore-size --ignore-checksum` | Chờ D3, không áp dụng chung |
| Lịch sử | `--onedrive-no-versions` | Không đưa vào mặc định, xem 4.10 |
| Bản vá | `--vfs-write-back-max-tries 10`, `--vfs-recycle-bin`, `--log-file-utf8-bom` | Chỉ bản thử đã xác nhận hỗ trợ |

[NGUỒN: https://rclone.org/docs/, 12/12/2026] [NGUỒN: https://rclone.org/flags/, 12/12/2026] Danh sách mức log công bố gồm `DEBUG`, `INFO`, `NOTICE`, `ERROR`. [chưa xác minh] Không suy ra binary chắc chắn từ chối `WARNING`. Thử đọc trợ giúp và khởi động cô lập. [chưa xác minh] Ba cờ bản vá, `minimal_scopes`, các trường RC mở rộng, `bench-refresh` và `-DryRun` của script chưa được xác nhận trên máy.

**Đo hiệu năng.** [NGUỒN: https://rclone.org/commands/rclone_mount/, 12/12/2026] [NGUỒN: https://rclone.org/docs/, 12/12/2026] Thử một biến mỗi lần trên cùng bộ mẫu sau 2.2. So nhiều tệp nhỏ, tệp lớn bị ngắt, đọc ngẫu nhiên, lưu Office và chạy cả hai ổ. Ghi thời gian hoàn tất, băng thông, RAM, đĩa, số yêu cầu, 429/503, số lần thử và tuổi mục chờ lâu nhất. `--transfers` điều chỉnh upload VFS song song, `--checkers` không điều chỉnh VFS. `--bwlimit` giới hạn băng thông, `--tpslimit` giới hạn giao dịch HTTP. Giảm song song nếu lỗi hoặc hàng đợi tăng.

[NGUỒN: https://rclone.org/onedrive/, 12/12/2026] So `vfs/refresh` cùng phạm vi với và không có `--onedrive-delta` bằng `bench-refresh` dự kiến. Kiểm tra danh sách giống nhau, thời gian và bộ nhớ, nhất là thư mục con có thể buộc liệt kê toàn drive. Không mặc định tiếp tục đúng byte sau khởi động lại. Chỉ giữ thay đổi nếu toàn vẹn đạt và số đo tốt hơn theo B5. Hoàn tác từng tham số sau 4.4.

### 5.3. Cải tiến và phụ thuộc

Độ khó và rủi ro là đánh giá triển khai. Các bước thử, tiêu chí đạt và hoàn tác áp dụng theo mục ghi trong bảng.

| ID | Cải tiến | Giá trị | Độ khó | Rủi ro | Ưu tiên | Phụ thuộc |
|---|---|---|---|---|---|---|
| CT-01 | Bảo vệ xóa và phục hồi hai lớp | Giữ bản cuối | Cao | Mất bản bẩn | P0 | 4.1, D1 |
| CT-02 | Bảo vệ RC, cấu hình và OAuth | Hạn chế lộ bí mật | Cao | Mất quyền truy cập | P0 | 4.2, D2 |
| CT-03 | Xác minh sau tải | Phát hiện hỏng dữ liệu | Vừa | Báo sai Office | P0 | 4.3, D3 |
| CT-04 | Dừng êm và phục hồi | Tránh ngắt upload | Cao | Bỏ sót tệp mở | P0 | 4.4, RC đã bảo vệ |
| CT-05 | Giữ lịch sử trước tối ưu | Duy trì khả năng phục hồi | Thấp | Mất phiên bản | P0 | 4.10, B4 |
| CT-06 | Tái tạo phiên có giới hạn | Giảm tải lại thất bại | Cao | Ghi trùng | P1 | 4.5, CT-03, D4 |
| CT-07 | Phân loại, pause và tiếp tục | Giảm lặp lỗi | Cao | Kẹt tệp bẩn | P1 | 4.6, CT-04, CT-06 |
| CT-08 | Hợp nhất lịch và vòng đời | Dừng từng ổ độc lập | Vừa | Hai chủ thể cùng chạy | P1 | 4.8, CT-04 |
| CT-09 | Giám sát, Tray và quản lý cache | Phát hiện lỗi sớm | Vừa | Probe sai, đầy đĩa | P1 | 4.7, CT-07, CT-08 |
| CT-10 | Tiếng Việt, hiệu năng, delta | Dễ tra cứu, giảm tải | Vừa | Sai parser, tăng API | P2 | 4.9, 5.2, B5 |
| CT-11 | Ghép phiên và kiểm soát API Dashboard | Ngăn lộ phiên điều khiển | Cao | Cấp nhầm phiên | P0 | 5.6–5.7, CT-02, D5 |
| CT-12 | Sáu tab, cửa sổ Edge và SSE | Thao tác đúng ổ, giảm polling | Vừa | Dữ liệu cũ, lệnh trùng | P1 | 5.4–5.9, CT-09, CT-11, D6 |
| CT-13 | Xuất ZIP chẩn đoán đã lọc | Chia sẻ bằng chứng an toàn | Vừa | Lộ bí mật | P0 | 5.8, CT-02, CT-11 |

### 5.4. GUI Windows · phạm vi phát triển

**Đề xuất triển khai theo ba bước ở 6.4.** [TỪ FILE] Giữ Win32 System Tray, cửa sổ Edge App Mode và Web UI nhúng trong `rclone-winmgr.exe`. Trình quản lý là chủ thể duy nhất ra lệnh cho hai PID hiện hữu. Tray và sáu tab dùng chung trạng thái, quyền và quy tắc ở mục 4. Không tạo thêm mount, cơ chế tự khởi động hay bản sao `rclone.conf` cho GUI.

[NGUỒN: https://rclone.org/changelog/, 12/12/2026] [NGUỒN: https://rclone.org/commands/rclone_gui/, 12/12/2026] [NGUỒN: https://rclone.org/gui/, 12/12/2026] `rclone gui` có từ v1.74.0, được đưa ra khỏi giai đoạn beta ở v1.76.0. GUI có sẵn cung cấp Dashboard, Explorer, Remotes, Mounts, Serves và Settings. Lệnh khởi động RC và máy chủ giao diện, có thể trỏ giao diện tới RC khác. Tài liệu chưa xác nhận một bảng điều khiển đồng thời hai PID với quy tắc phục hồi của mục 4.

| Nhu cầu | Tận dụng sẵn có | Phạm vi riêng của winmgr |
|---|---|---|
| Theo dõi mount | RC từng tiến trình | Một cửa sổ cho cả X: và Y: |
| Vận hành nền | `rclone.exe` thực hiện truyền | Tray, cảnh báo và Stop theo từng ổ |
| Xử lý lỗi | `vfs/queue`, `vfs/stats`, `core/stats` | Giải thích tiếng Việt, kiểm tra trước retry |
| Xác thực | Luồng được duyệt ở 4.2 | Hướng dẫn theo remote, khóa nhánh chưa duyệt |
| Phục hồi | Thùng rác dịch vụ | Phân biệt bản local, cloud và chưa xác nhận |

[TỪ FILE] [cmd/gui/gui.go](cmd/gui/gui.go), `dist.zip` khoảng 297 KB và `golang.org/x/sys/windows` trong [go.mod](go.mod) là mô tả của phương án gốc. [chưa xác minh] Kiểm tra đúng commit và kích thước tệp trước khi so sánh. Không dùng kích thước ZIP để suy ra RAM.

[NGUỒN: https://pkg.go.dev/embed, 12/12/2026] Nhúng HTML5, CSS Variables, Vanilla ES Modules và icon bằng `//go:embed ui/*` hoặc tài nguyên Go tương ứng. [TỪ FILE] Mục tiêu không thêm dependency ngoài, không cần Node.js, Electron hoặc WebView2 SDK cài rời. Một binary cho **trình quản lý** vẫn cần `rclone.exe`, WinFsp và trình duyệt phù hợp cho cửa sổ web.

**Sơ đồ gốc để đối chiếu.** [TỪ FILE] Nhãn One-Time Token chỉ biểu thị bước xác nhận phiên ở 5.6. Không chuyển bí mật qua URL. `tenant_url` phụ thuộc D2. Ngân sách RAM và chu kỳ là mục tiêu kiểm thử.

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

### 5.5. Tray, cửa sổ và vòng đời

[NGUỒN: https://learn.microsoft.com/en-us/windows/win32/shell/notification-area, 12/12/2026] [NGUỒN: https://learn.microsoft.com/en-us/windows/win32/api/shellapi/nf-shellapi-shell_notifyiconw, 12/12/2026] [NGUỒN: https://learn.microsoft.com/en-us/windows/win32/api/synchapi/nf-synchapi-createmutexw, 12/12/2026] Dùng `Shell_NotifyIconW`, menu `CreatePopupMenu` / `TrackPopupMenu` và `CreateMutexW` trong phiên người dùng. Xử lý `ERROR_ALREADY_EXISTS` trước khi khởi động mount. Nếu đã có trình quản lý, yêu cầu đưa cửa sổ cũ lên trước khi xác định đúng chủ sở hữu. Không tự giành cổng. Thử khởi động lại Explorer, khôi phục icon, bàn phím và DPI với HICON 16×16/32×32.

- **Chuột trái** mở hoặc đưa cửa sổ lên trước. **Chuột phải** mở Bảng điều khiển, bật/tắt riêng X: hoặc Y:, làm mới thư mục, mở thùng rác, đăng nhập lại và Thoát êm. Tắt ổ trong phiên khác với lưu `enabled` cho lần đăng nhập sau.
- **Nút đóng cửa sổ** ngắt kết nối giao diện, giữ Tray và mount hoạt động. **Thoát êm** thực hiện 4.4 cho cả hai ổ. Nếu chỉ một ổ xả xong, ghi rõ ổ nào đã dừng, giữ trình quản lý theo dõi ổ còn lại. Chỉ báo hoàn tất khi cả hai đã dừng.
- **Balloon/Toast** chỉ thông báo khi cần xử lý hoặc khi hoàn tất Stop đã yêu cầu. Gộp theo ổ, tệp và loại lỗi tới khi tình trạng thay đổi. Không hiển thị đường dẫn nhạy cảm. Duy trì cảnh báo trong tab nếu Windows ẩn thông báo.

**Quy tắc tổng hợp đề xuất, xét từ trên xuống.** Mỗi ổ vẫn có nhãn chữ, lý do và thời điểm cập nhật. `PAUSED` và `SYNCING` là trạng thái hiển thị, không thay đổi máy trạng thái 4.7.

| Màu | Điều kiện | Hành động |
|---|---|---|
| Đỏ | `NEEDS_AUTH` hoặc `FAILED` | Mở đúng ổ và nguyên nhân |
| Vàng | `DEGRADED`, `BACKOFF`, `PAUSED`, mất RC hoặc dữ liệu cũ | Kiểm tra hàng đợi và kết nối |
| Vàng | `STARTING`, `STOPPING` hoặc ổ bật chưa sẵn sàng | Chờ kết quả, không lặp lệnh |
| Xanh dương | `uploadsInProgress > 0` hoặc `uploadsQueued > 0` | Theo dõi, không suy đã hoàn tất |
| Xanh lá | Có ổ bật, mọi ổ bật khỏe, không tồn việc | Hiện phạm vi đã xác minh |
| Xám | Mọi ổ chủ động tắt, không còn việc tồn | Mở khi cần |

[TỪ FILE] Giữ ca thử health check chậm hoặc lỗi 1–2 lần. Chưa chốt ngưỡng chuyển trạng thái (B5). Nếu mất mẫu, hiện “Chưa xác định” ngay, không giữ màu xanh cũ.

**Khởi chạy Edge (`cmd/winmgr/appwindow_windows.go`).** [TỪ FILE] Mẫu gốc sau đây chỉ phục vụ truy vết. **Không sử dụng lệnh chứa token này.**

```text
  msedge.exe --app="http://127.0.0.1:<port>/?token=<one_time_token>" --user-data-dir="%LOCALAPPDATA%\rclone-winmgr\ui-profile" --window-size=480,700
  ```

Thay URL bằng `http://127.0.0.1:<port>/` không có bí mật. Tách đối số khi tạo tiến trình, xác minh đường dẫn Edge và profile local. Không lấy chương trình hoặc tham số tùy ý từ Web UI. [NGUỒN: https://learn.microsoft.com/en-us/deployedge/microsoft-edge-browser-policies/backgroundmodeenabled, 12/12/2026] [NGUỒN: https://learn.microsoft.com/en-us/deployedge/microsoft-edge-browser-policies/userdatadir, 12/12/2026] Edge có thể tiếp tục chạy nền, chính sách quản trị có thể ghi đè `--user-data-dir`. Vì vậy, không cam kết 0 MB hoặc kết thúc mọi tiến trình Edge. Không đóng cưỡng bức trình duyệt của người dùng.

[chưa xác minh] Kiểm tra `msedge --app`, `--window-size=480,700` và `%LOCALAPPDATA%\rclone-winmgr\ui-profile` trên máy đích khi Edge đang mở, bị quản lý hoặc không có sẵn. Xác nhận kích thước thực và profile. Nếu không đạt, dùng phương án D6 với cùng điều kiện xác thực. Nếu không mở được phiên an toàn, giữ Tray, bỏ phiên lỗi và quay lại trình quản lý đã xác minh.

### 5.6. Bảo vệ phiên Dashboard trước khi cho phép điều khiển

[NGUỒN: https://www.rfc-editor.org/rfc/rfc6265, 12/12/2026] [NGUỒN: https://cheatsheetseries.owasp.org/cheatsheets/Session_Management_Cheat_Sheet.html, 12/12/2026] Cookie có thể được gửi tới cổng khác trên cùng host. Mã phiên trong URL có thể lọt vào lịch sử và log. `HttpOnly` và `SameSite=Strict` không cô lập các dịch vụ cùng host theo cổng. Trong `cmd/winmgr/security.go`, tách thông tin xác thực RC, phiên Dashboard và OAuth Microsoft.

**Luồng đề xuất theo D5.** Thử bằng phiên giả trước, không dùng token thật trong kiểm thử.

1. Bind máy chủ trên `127.0.0.1:<port>` riêng, tránh cổng RC và callback. Tray mở trang tĩnh chưa chứa dữ liệu. Chỉ cho bắt đầu ghép phiên sau thao tác tại Tray. Không trả bí mật, cấu hình hoặc trạng thái từ `GET /`.
2. [NGUỒN: https://pkg.go.dev/crypto/rand, 12/12/2026] Máy chủ sinh giá trị ngẫu nhiên 32 byte bằng `crypto/rand`. Gắn yêu cầu chờ với lần mở, trình duyệt yêu cầu và hạn 30 giây theo thiết kế gốc. Hiển thị mã đối chiếu trên cửa sổ và Tray. Chỉ cho đổi yêu cầu một lần sau khi người dùng xác nhận mã trùng tại Tray. Từ chối yêu cầu khác đang tranh phiên, hết hạn hoặc dùng lại. Không tự duyệt yêu cầu đầu tiên.
3. Trả cookie phiên `HttpOnly; SameSite=Strict` giới hạn đường dẫn API và bằng chứng phiên riêng chỉ giữ trong bộ nhớ trang sau khi duyệt. Yêu cầu bằng chứng này qua header cho các API trả dữ liệu riêng. Không cho lấy lại bằng chứng chỉ bằng cookie. Không ghi URL bí mật, token hoặc mã ghép phiên vào lịch sử, log, ổ đĩa, clipboard hay gói chẩn đoán.
4. [NGUỒN: https://cheatsheetseries.owasp.org/cheatsheets/Cross-Site_Request_Forgery_Prevention_Cheat_Sheet.html, 12/12/2026] Kiểm tra `Host` theo địa chỉ và cổng thật. Với thao tác ghi, kiểm tra `Origin` trùng đầy đủ scheme, host, port, phiên đang hiệu lực và `X-WinMgr-CSRF` gắn với phiên. Từ chối Origin thiếu, `null` hoặc sai trên đường ghi từ Dashboard. Riêng yêu cầu ghép phiên ban đầu chỉ dùng thử thách chờ và xác nhận Tray, không cấp quyền mount. Không mở CORS tùy ý. Callback OAuth dùng listener riêng theo 5.8, không đi qua API ghi Dashboard. Không chuyển tiếp URL, đối số hay tên lệnh RC từ trình duyệt.
5. Ràng buộc thời hạn phiên ở máy chủ (B6), thu hồi khi thoát, khởi động lại hoặc hết hạn. Giới hạn số phiên, tốc độ yêu cầu và kích thước dữ liệu. Chỉ phục vụ tài nguyên nhúng, không cho nhúng trang vào khung ngoài. Hiển thị tên tệp và log như văn bản. Phản hồi chứa dữ liệu riêng không được lưu cache.

**Kiểm tra và hoàn tác.** Thử mở URL sạch bên ngoài Tray, xác nhận sai mã, phát lại, dùng cookie đơn lẻ, sai Origin, sai cổng và phiên hết hạn. Không yêu cầu nào được đọc nội dung riêng hay gửi lệnh RC. Nếu thất bại, tắt Web UI, thu hồi phiên và giữ quản lý nền. Trường hợp bí mật đã lộ xử lý theo 4.2.

### 5.7. Trạng thái thời gian thực và hợp đồng API

[NGUỒN: https://html.spec.whatwg.org/multipage/server-sent-events.html, 12/12/2026] `EventSource` có thể tự kết nối lại. Khi đóng giao diện, gọi `close()`, đồng thời xử lý mất kết nối phía máy chủ. Đề xuất giữ `GET /api/events` dưới dạng SSE chỉ báo có cập nhật bằng số thứ tự, không truyền tên tệp, log hoặc hàng đợi qua kênh chỉ có cookie. Giao diện lấy dữ liệu đã lọc ở `GET /api/state` theo 5.6. Khi phiên hết hiệu lực, dừng luồng và không tự ghép lại. HTTP 204 cho lần kết nối lại có thể dừng chu kỳ tự nối.

1. [TỪ FILE] Khi `activeSSEClients > 0`, dùng một bộ thu thập chung mỗi `1.5s` cho `vfs/stats`, `vfs/queue`, `core/stats` trên từng ổ bật. Hai ổ tương ứng tối đa sáu lượt RC mỗi chu kỳ quan sát thường, không nhân theo số cửa sổ. Không chồng lượt, không để Y: chậm chặn X:. Chỉ gửi thông báo khi có thay đổi. Nút làm mới đọc bản trạng thái mới nhất, không kích hoạt probe ghi.
2. Khi khách cuối ngắt (`activeSSEClients == 0`), dừng ticker nhanh. Giữ kiểm tra nền mỗi 5 phút theo 4.7 và tiếp tục xử lý Stop, retry, xác thực và cảnh báo. Lấy mẫu ngay sau thao tác quản lý. Không đồng nhất số kết nối SSE với số cửa sổ nhìn thấy.
3. Dùng thứ tự tăng trong từng lần chạy. Khi mất kết nối hoặc PID đổi, lấy lại toàn bộ trạng thái, loại kết quả cũ, không tự phát lại lệnh ghi. Mỗi ổ có thời điểm đo, nhận diện phiên tiến trình, trạng thái và khả năng hỗ trợ. Giới hạn dữ liệu chờ của khách chậm. Không thay lỗi đọc bằng số 0.

**API nội bộ dự kiến của winmgr trong `cmd/winmgr/webui.go`**, không phải lệnh có sẵn của rclone. [TỪ FILE] Giữ các đường dẫn gốc. Áp dụng 5.6 trước khi gọi manager. Dữ liệu thay đổi phải có bước xem trước theo 2.2 và đối chiếu lại ngay trước khi thực hiện. Tác vụ dài trả trạng thái đã nhận, chỉ báo thành công sau kiểm tra.

| Method và đường dẫn | Hành vi | Điều kiện riêng |
|---|---|---|
| `GET /` | Tải SPA nhúng | Không nhận `?token=...` |
| `GET /api/events` | SSE báo có thay đổi | Phiên hợp lệ, chỉ số thứ tự |
| `GET /api/state` | Trạng thái hai ổ đã lọc | Phiên và bằng chứng trong bộ nhớ |
| `POST /api/mounts/{id}/toggle` | Đặt trạng thái đích bật hoặc tắt | Không đảo mù khi bấm lặp |
| `POST /api/mounts/{id}/refresh` | Làm mới cache thư mục | Giới hạn đường dẫn theo ổ |
| `POST /api/mounts/{id}/bench-delta` | So hiệu năng theo 5.2 | Không tự bật delta |
| `POST /api/queue/{id}/retry` | Xét lại một mục | Khớp ổ, phiên tiến trình, ID tệp |
| `POST /api/queue/{id}/retry-all` | Duyệt nhóm đủ điều kiện | Xem trước, xác nhận phạm vi một ổ |
| `POST /api/auth/pkce/start` | Bắt đầu đăng nhập được phép | Một phiên chờ, gắn đúng remote |
| `POST /api/auth/browser-token/import` | Giữ tên thiết kế, không đăng ký mặc định | Không nhận token qua Dashboard |
| `GET /api/config` | Xem trường cấu hình được phép | Loại mọi bí mật |
| `PUT /api/config` | Kiểm tra và lưu cấu hình | Đối chiếu phiên bản trước khi lưu |
| `GET /api/logs` | Xem đoạn log đã che | Chỉ ổ hợp lệ, giới hạn số dòng |
| `POST /api/trash/open` | Mở đích phục hồi đã duyệt | Không nhận URL hoặc lệnh tùy ý |
| `POST /api/app/quit` | Yêu cầu thoát theo 4.4 | Không tự quit khi hết 60s |

Đề xuất bổ sung vào hợp đồng để thực hiện luồng đã nêu, chờ D5. `POST /api/session/start` tạo yêu cầu chờ và `POST /api/session/claim` đổi bằng chứng chờ đã được Tray duyệt. Không dùng hai đường này cho OAuth. Với các nút Mở ổ, Mở thư mục và Xuất gói, chỉ nhận ID nội bộ từ phiên đã xác nhận, giải quyết ở manager. Đề xuất `POST /api/mounts/{id}/open` chỉ mở ổ hoặc thư mục chứa mục đã biết, `POST /api/logs/export` chỉ trả ZIP đã kiểm tra theo 5.8. Nếu chưa hỗ trợ, vô hiệu hóa nút tương ứng.

**Quy tắc dùng lại yêu cầu.** Với hai API hàng đợi, quy ước `{id}` là mã ổ trong cấu hình. Mục đơn truyền thêm ID hàng đợi, thế hệ tệp và phiên tiến trình đã quan sát. Mỗi lệnh có mã yêu cầu chống gửi trùng. Khi thông tin đã cũ, trả xung đột và cập nhật giao diện. Nếu mất phản hồi, đọc trạng thái trước khi thử tiếp. Trường không có ở bản cũ hiển thị “Chưa hỗ trợ”. Không cho phép sửa hàng đợi khi thiếu định danh đáng tin cậy.

### 5.8. Sáu tab và cách xử lý

[TỪ FILE] Giao diện gọn kiểu OneDrive / Mountain Duck, mục tiêu 480×700. Dùng `Segoe UI Variable` / `Segoe UI`, hỗ trợ `@media (prefers-color-scheme: dark)`, tab bằng bàn phím, tiêu điểm rõ, cuộn khi phóng to. Mỗi thông báo nêu ổ, tình trạng và hành động tiếp theo. Chỉ mở nút khi manager xác nhận điều kiện. Trước mọi thay đổi áp dụng 2.2.

#### 1 · Tổng quan

[TỪ FILE] Mẫu bố cục dưới đây dùng số liệu minh họa. Nhãn “Cá nhân” và “SharePoint” cần B1 xác nhận. Không lấy tốc độ, dung lượng, số lỗi hay độ trễ trong mẫu làm số đo.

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

[NGUỒN: https://rclone.org/rc/, 12/12/2026] Ánh xạ `diskCache.bytesUsed`, `uploadsQueued`, `uploadsInProgress` theo từng ổ. Mẫu số là giới hạn cấu hình đang hiệu lực. Khi không đặt trần, chỉ hiển thị số byte dùng. `core/stats.speed` là tốc độ trung bình của nhóm, không tách thành hai chiều tức thời. Khi thiếu số liệu riêng, hiện một tốc độ có nhãn đúng hoặc “Chưa đo”. Khi có tệp pause thì trạng thái tổng hợp phải theo 5.5, không dùng nhãn “Đang đồng bộ” của mẫu để che lỗi.

#### 2 · Hàng đợi và lỗi tải lên

[TỪ FILE] Giữ `423 Resource Locked` và `423 resourceLocked` làm mẫu kiểm thử cho cùng trạng thái khóa. Hiện ba nhóm **Đang tải lên / Chờ đẩy**, **Tạm dừng cần xử lý**, **Vừa hoàn tất**. Chỉ ghi hoàn tất với bằng chứng thành công đúng tệp, đối chiếu theo 4.3. Mục biến mất khỏi `vfs/queue` hoặc PID đổi chưa đủ bằng chứng.

| Loại | Thông báo tiếng Việt đề xuất | Hành động |
|---|---|---|
| `locked` · 423 | Tệp đang khóa. Kiểm tra người đang chỉnh sửa. | Thử lại sau khi mở khóa |
| `auth` · 401 | Không xác thực được. Kiểm tra phiên đăng nhập. | Mở tab OAuth khi cần |
| 403 | Tài khoản có thể thiếu quyền truy cập. | Kiểm tra quyền hoặc liên hệ IT |
| `permanent` · 400 | Kiểm tra tên, đường dẫn và mục trùng. | Mở thư mục chứa file, sửa lỗi cụ thể |
| `transient` · 429, 5xx, timeout | Đang chờ dịch vụ hoặc kết nối ổn định. | Hiện thời điểm được thử lại |
| Chưa phân loại | Chưa đủ dữ liệu để thử lại an toàn. | Mở nhật ký đã che |

[NGUỒN: https://support.microsoft.com/en-us/onedrive/what-are-file-path-length-limits, 12/12/2026] Giới hạn 400 ký tự áp dụng cho toàn đường dẫn tệp trên OneDrive/SharePoint đám mây, gồm tên tệp. Không suy lỗi độ dài từ HTTP 400. Đối chiếu mã trả về và thử đường dẫn gốc với tên rút ngắn trên mẫu.

[NGUỒN: https://rclone.org/rc/, 12/12/2026] [TỪ FILE] `expiry = 0s` là ý định cho phép xếp lịch ngay. RC nhận **số giây dạng số** như `expiry=0`, không đảm bảo tải tức thì, tự bỏ pause hoặc thay đổi lượt đã chạy. Chỉ gọi `vfs/queue-set-expiry` sau khi xác nhận năng lực theo 4.6. Nút “Đẩy lại ngay” chỉ xét một tệp. Với “Đẩy lại tất cả”, hiển thị mục chọn và mục bỏ qua, loại tệp đang chạy, còn khóa, chưa đủ quyền, thay đổi ở đích hoặc chưa hết `Retry-After`. Nếu kết quả không rõ, dừng nhóm còn lại và đối soát. Không xóa tệp bẩn để hủy thao tác.

#### 3 · OAuth trình duyệt

1. Chọn `onedrive` hoặc `emc-va`, xác nhận drive và loại ứng dụng. Cho nhập Client ID công khai nếu phù hợp. Chỉ hiển thị lựa chọn `minimal_scopes` khi được hỗ trợ. Không thu `client_secret` ở Dashboard.
2. [NGUỒN: https://learn.microsoft.com/en-us/entra/identity-platform/reply-url, 12/12/2026] [NGUỒN: https://www.rfc-editor.org/rfc/rfc8252, 12/12/2026] Tài liệu gốc nêu `http://localhost:53682/`, phương án GUI nêu `127.0.0.1:53682`. Chọn đúng URI đã đăng ký, dùng nhất quán trong luồng PKCE S256 và kiểm thử callback loopback. Không tự thay hostname. Với HTTP trên `127.0.0.1`, kiểm tra cấu hình manifest theo Microsoft. Nếu cổng bận, hủy lượt. Không nhập chung với cổng Dashboard.
3. Đối chiếu `state`, thời hạn và remote, thử đọc metadata đúng `drive_id`, `drive_type` trước khi lưu theo 4.2. Không gửi `refresh_token` về UI. Chỉ chuyển `NEEDS_AUTH → STARTING` sau xác nhận, sau đó đánh giá sức khỏe. Sai tài khoản, hủy hoặc từ chối consent thì giữ cấu hình hợp lệ cũ.
4. [TỪ FILE] Phương án dự phòng `tenant_url` đã được tích hợp tại 4.2. Không cung cấp nút sao chép lệnh DevTools hoặc dán JSON chứa token. Nếu bị chặn, hướng dẫn liên hệ IT. Kiểm thử v2.0/v2.1 bằng dữ liệu giả.

#### 4 · Cấu hình và tối ưu

- Đọc giá trị thực tế từng ổ cùng giá trị dự kiến ở 5.2. Kiểm tra kiểu, đơn vị, phạm vi, cổng, ký tự ổ, đường dẫn cache và cờ hỗ trợ. Không cho nhập đoạn lệnh. Khóa `hard_delete = false`. Vô hiệu hóa `--vfs-recycle-bin` đến khi đạt D1 và kiểm thử phục hồi. Không biến `--onedrive-no-versions` thành công tắc một chạm.
- Hiện khác biệt, phạm vi ảnh hưởng và yêu cầu khởi động lại. Mô phỏng tạo đối số đã che, xác nhận trước khi lưu. Sao lưu `mounts.json`, kiểm tra lại phiên bản, ghi thay thế an toàn rồi đọc lại. Chỉ khởi động lại đúng ổ sau 4.4. Nếu thất bại, phục hồi cấu hình hợp lệ và đối soát theo 2.2.
- Nút “Đo thử thời gian refresh” thực hiện 5.2. `vfs/refresh recursive=true` đo cấu hình đang chạy. Muốn so bật/tắt delta cần hai lượt tương đương trên cấu hình thử riêng. Không tự sửa mount đang dùng.

#### 5 · Thùng rác hai lớp

[NGUỒN: https://learn.microsoft.com/en-us/windows/win32/shell/knownfolderid, 12/12/2026] Dùng đích Shell `FOLDERID_RecycleBinFolder` cho Windows. [TỪ FILE] `explorer.exe shell:RecycleBinFolder` là lệnh ứng viên [chưa xác minh] trên máy đích. Thử mở chỉ đọc khi chạy bằng tài khoản thường. Nút OneDrive/SharePoint phải trỏ tới URL HTTPS đã xác nhận theo ổ (B6). Chưa rõ thư viện thì vô hiệu hóa nút.

Danh sách gần đây phân biệt “Đã giữ bản local”, “Đã xác nhận thùng rác Windows”, “Đã xác nhận thùng rác cloud” và “Chưa xác định”. Chỉ ghi kết quả có bằng chứng từ 4.1. Khi mất ánh xạ staging hoặc thiếu lịch sử, không khẳng định tệp có thể phục hồi. Thử phục hồi dưới tên mới, không ghi đè từ GUI.

#### 6 · Nhật ký và gói chẩn đoán

[NGUỒN: https://cheatsheetseries.owasp.org/cheatsheets/Logging_Cheat_Sheet.html, 12/12/2026] Đọc UTF-8 có hoặc không BOM, lọc theo X:/Y:, mức thực tế và từ khóa tiếng Việt. Giữ `WARNING` nếu có trong log, không ép binary dùng mức chưa xác nhận. Xử lý file xoay vòng, giới hạn số dòng và không nhận đường dẫn tự do.

1. Xem trước danh sách trường và nội dung đã che. Chỉ xuất trạng thái, phiên bản, mã lỗi, mốc giờ và bản ghi được phép. Loại cấu hình thô, token, secret, cookie, header, URL có chữ ký, đường dẫn cá nhân và nội dung tệp. Không lưu từ khóa nhạy cảm trong URL.
2. Thử bằng chuỗi bí mật giả, kể cả trong JSON lồng và lỗi nhiều dòng. Tạo ZIP ở vùng riêng, kiểm tra lại từng mục sau giải nén. Nếu không chứng minh đã che, hủy xuất. Không tự gửi đi.
3. Khi lỗi, khóa xuất, loại bản tạm do tác vụ tạo, giữ log gốc. Nếu đã lộ thông tin, thu hồi theo 4.2.

### 5.9. Cấu trúc module GUI

[TỪ FILE] Giữ cây dự kiến để đối chiếu với 5.1. Ghi chú `health.go` chỉ mô tả probe ghi tùy điều kiện 4.7. Nhánh importer trong `auth_browser.go` chưa được phép nhận token thật. `security.go` áp dụng 5.6. `tray_stub.go` hỗ trợ test/lint, không thay thế kiểm thử Windows.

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

## 6. Kế hoạch kiểm thử và triển khai

### 6.1. Quy chuẩn và lệnh gốc

[TỪ FILE] Theo `AGENTS.md` và `CONTRIBUTING.md` được dẫn trong bản gốc, giữ tương thích CLI/RC. Logic riêng của nhà cung cấp ở `backend/<tên>/<tên>.go`, cấu trúc API ở `api/types.go`. Tái sử dụng `lib/*` và `fs/fserrors`. Không đặt nhánh riêng OneDrive trong `fs/` hoặc `vfs/`. Tách phần Win32 khỏi logic đa nền tảng.

[TỪ FILE] Giữ nguyên các lệnh sau. Đây là cú pháp shell kiểu POSIX, chưa chạy trong lần thẩm định này. [BIẾT CHẮC] Không dán nguyên tiền tố gán biến vào PowerShell. Dùng môi trường build tách biệt, không có thông tin xác thực thật. Chỉ thử `./cmd/winmgr/...` khi module đã tồn tại.

```sh
RCLONE_CONFIG="/notfound" go test ./...
make quicktest
golangci-lint run ./...
RCLONE_CONFIG="/notfound" go test -v ./backend/onedrive/... ./lib/oauthutil/... ./vfs/... ./fs/log/... ./cmd/winmgr/...
GOOS=windows GOARCH=amd64 go build -o build/rclone.exe .
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -ldflags "-H=windowsgui" -o build/rclone-winmgr.exe ./cmd/winmgr
```

[chưa xác minh] Đọc Makefile để xác nhận phạm vi `make quicktest`. Kiểm tra bản build có lệnh mount, WinFsp hoạt động và Tray chạy trong phiên Windows thường. So bản gốc và bản vá với cùng bộ ca 4.1–4.10, dùng mock cho lỗi Graph, OAuth, parser Browser Token và Shell. Kiểm thử hồi quy CLI/RC cũ, hệ điều hành khác cho phần lõi dùng chung. Không mở rộng triển khai ngoài Windows.

### 6.2. Thứ tự phát hành

| Đợt | Việc thực hiện | Điều kiện chuyển tiếp | Nếu không đạt |
|---|---|---|---|
| 0 · Chỉ đọc | 2.1–2.2, kiểm kê theo 4.8 | Khôi phục thử được, biết đúng ổ | Giữ nguyên vận hành, chặn thao tác nguy hiểm |
| 1 · P0 | CT-01–05, CT-11, CT-13 trên mẫu cô lập | Không mất bản, không lộ bí mật | Dừng ghi, phục hồi theo mục 4 |
| 2 · P1 | CT-06–09, CT-12, mô phỏng lịch và mạng | Retry hữu hạn, không kẹt hoặc chạy trùng | Rút từng thay đổi sau đối soát |
| 3 · P2 | CT-10, đo riêng rồi đo đồng thời | Log rõ, không giảm toàn vẹn | Trả từng tham số về mốc trước |
| 4 · Thí điểm | `deploy-windows.ps1 -DryRun`, thử từng ổ | Đạt phiếu 6.2 và G01–G12 | Dừng êm, khôi phục một bộ điều khiển |
| 5 · Vận hành | Bật hai ổ và một lịch đăng nhập | Đạt sau đăng nhập lại và thử Stop | Cô lập ổ lỗi, bảo toàn ổ còn lại |

**Phiếu nghiệm thu trên `Manh-Desktop`** · [cần bổ sung] B5. Ghi theo ổ, thời điểm, binary/commit, tham số đã che, ca thử, kết quả mong đợi, thực tế, bằng chứng phục hồi và trạng thái đạt/chưa đạt. Chưa có ca nào được xác nhận đã chạy trong tài liệu này.

- [ ] X: và Y: đúng tài khoản, cổng, cache, trạng thái. Stop một ổ không tự bật lại.
- [ ] Lưu Office, chờ xả, đọc độc lập, mở được bản cloud mới nhất.
- [ ] Delete mẫu bẩn, đã cache, chỉ có cloud và lỗi Shell đều phục hồi hoặc bị chặn an toàn. Nút Thùng rác mở đúng thư viện.
- [ ] Kiểm tra 404 giữa chunk, mất phản hồi cuối, giới hạn ba lượt theo D4, 400/401/403/423/429/5xx và tệp tốt xen kẽ.
- [ ] Xác thực trình duyệt được phép, gia hạn sau đăng nhập lại, từ chối truy cập trái phép, log đúng tiếng Việt và không lộ bí mật.
- [ ] Thử mất mạng, gần đầy cache, sửa đồng thời, Stop hết hạn, phục hồi và hoàn tác về bản cũ.

### 6.3. Hướng dẫn người dùng sau triển khai

1. **Mở bảng điều khiển** bằng chuột trái trên Tray. Nếu được yêu cầu ghép phiên, chỉ xác nhận khi mã trên Tray và cửa sổ trùng nhau. Đóng cửa sổ để tiếp tục chạy nền. Dùng “Thoát êm” khi muốn dừng toàn bộ.
2. **Trước khi sửa**, kiểm tra đúng ổ và tài khoản. Nếu chưa có Tray, nhờ người quản lý kiểm tra theo 2.1.
3. **Sau khi lưu**, đóng Office, chờ hàng đợi trống và kiểm tra bản mới trên web trước khi xóa hoặc tắt máy. Nếu chưa chắc, lưu thêm bản ngoài ổ mount.
4. **Khi báo khóa**, phối hợp người đang mở tệp rồi thử lại một lần. Nếu hai phía cùng sửa, giữ cả hai. Khi `NEEDS_AUTH`, đăng nhập theo luồng được duyệt. Không gửi token hoặc toàn bộ log.
5. **Khi xóa nhầm**, dừng sửa, kiểm tra thùng rác đúng tài khoản và bản cứu hộ local. Khôi phục sang tên mới. Nếu chưa từng tải lên, ưu tiên bản local. Không xóa cache hoặc chạy sync để sửa.
6. **Khi thoát**, dùng Stop để dừng một ổ hoặc “Thoát êm” để dừng toàn bộ. Chờ xác nhận. Nếu quá thời gian, báo ổ, giờ, mã lỗi và trạng thái hàng đợi đã che thông tin riêng.

### 6.4. Lộ trình GUI và kiểm thử chấp nhận

[TỪ FILE] Giữ ba bước phát triển. Các bước 1–3 dùng mock và dữ liệu mẫu theo 2.2 trước khi mở thao tác ghi tại đợt thí điểm 6.2.

| Bước | Thành phần | Điều kiện qua | Hoàn tác |
|---|---|---|---|
| 1 · P0 | `security.go`, `webui.go`, `auth_browser.go`, `webui_test.go` | Từ chối sai phiên, không rò bí mật | Tắt server, thu hồi phiên thử |
| 2 · P1 | `ui/index.html`, `ui/style.css`, `ui/app.js` | Sáu tab đúng dữ liệu và quyền | Trả giao diện chỉ đọc đã xác minh |
| 3 · P1 | `icons_windows.go`, `tray_windows.go`, `appwindow_windows.go`, `manager.go` | Không trùng tiến trình, Stop an toàn | Dừng theo 4.4, phục hồi theo 4.8 |

[TỪ FILE] Lệnh thử riêng trên Linux trước bước build ở 6.1. [chưa xác minh] Chỉ chạy khi module đã có. Xác nhận các tệp chỉ dành cho Windows được tách khỏi bộ test nền tảng khác.

```sh
RCLONE_CONFIG="/notfound" go test -v ./cmd/winmgr/...
```

| Ca kiểm thử | Mô phỏng hoặc thao tác trên bản sao | Kết quả bắt buộc |
|---|---|---|
| G01 · Bảo mật | Hết 30s, dùng lại mã, thiếu CSRF, sai Origin | Không lộ dữ liệu hoặc thay đổi mount |
| G02 · SSE | 0 → 1 → 2 → 0 khách, mất mạng | Một ticker, không rò kết nối, nền còn chạy |
| G03 · Hai ổ | Y: mất RC, X: vẫn tải | X: cập nhật, Y: báo chưa rõ |
| G04 · Retry | ID trùng hai ổ, bấm lặp, PID đổi | Không gửi nhầm ổ hoặc tải hai lần |
| G05 · Office | Mô phỏng 423, sau đó mở khóa | Báo một lần, xác minh trước retry |
| G06 · OAuth | Sai callback, sai drive, từ chối consent | Không ghi token hoặc đổi remote sai |
| G07 · Cấu hình | Hai cửa sổ sửa, lỗi ghi, cờ lạ | Giữ bản hợp lệ, báo xung đột |
| G08 · Phục hồi | Sparse, pending, Shell hủy, đích đổi | Chặn hoặc khôi phục đúng byte |
| G09 · Tray | Đóng cửa sổ, mất Explorer, đăng nhập lại | Một manager, không dừng nhầm mount |
| G10 · Thoát | Một ổ xả quá 60s, `WM_QUERYENDSESSION` | Không ép dừng hoặc báo thành công giả |
| G11 · Log | UTF-8, BOM, rotate, bí mật giả, ZIP | Đúng dấu, không còn dữ liệu nhạy cảm |
| G12 · Hiển thị | Edge bị chặn, DPI cao, bàn phím, tối/sáng | Có lối vận hành an toàn, không mất nút |

**Đo tài nguyên tại `Manh-Desktop`.** [TỪ FILE] 99% thời gian đóng cửa sổ là giả định sử dụng. Mục tiêu khi thu gọn là `< 15 MB` RAM cho manager và CPU xấp xỉ 0%, tổng HTML/CSS/JS dưới 40 KB. Chưa có kết quả thực đo. Đề xuất đo kích thước trước nén, bộ nhớ riêng thường trú và CPU trung bình/đỉnh trong Task Manager hoặc công cụ tương đương. Ghi cùng loại chỉ số và đơn vị ở mọi lần đo.

Đo riêng manager, hai PID rclone và phần Edge phát sinh thêm. So trước mở, khi mở, sau đóng, sau nhiều lần mở lại và qua ít nhất một chu kỳ nền 5 phút. Ghi số khách SSE, số lượt RC, độ trễ và bộ nhớ còn giữ. Không gán RAM Edge về 0 chỉ vì đóng cửa sổ. Nếu vượt mục tiêu, đối chiếu số vòng polling, dữ liệu log và danh sách hàng đợi trước khi đổi công nghệ. B6 [cần bổ sung] gồm số đo và môi trường thực tế.

# Phần 2. Nhật ký thẩm định

| # | Vị trí | Vấn đề | Đã làm | Lý do | Mức độ |
|---|---|---|---|---|---|
| 1 | KN-13, A4 | Đồng nhất dirty với bản đầy đủ | Chặn thiếu vùng, giữ bản cứu hộ | Sparse có thể thiếu byte | Nghiêm trọng |
| 2 | KN-13, A4 | Di chuyển bản duy nhất, tin tuyệt đối Shell | Sao chép trước, kiểm tra hủy và phục hồi | Tránh mất bản cuối | Nghiêm trọng |
| 3 | KN-6, C | Bật xóa phiên bản đại trà | Tách cờ khỏi mặc định | Bỏ cờ không khôi phục lịch sử | Nghiêm trọng |
| 4 | B2, C | Nhập token trình duyệt khi tenant chặn | Giữ phương án có điều kiện, bỏ hướng dẫn lấy token | Tránh lộ phiên và vượt chính sách | Nghiêm trọng |
| 5 | C, RC | Thiếu xác thực và bảo vệ cấu hình | Thêm ACL, mã hóa, kiểm tra truy cập | RC có quyền rộng | Nghiêm trọng |
| 6 | KN-12 | Coi hai cờ bỏ kiểm tra là bắt buộc | Tách ngoại lệ từng ổ, kiểm tra lại | Tránh bỏ sót bản hỏng | Nghiêm trọng |
| 7 | KN-8 | Hết thời gian vẫn có thể thoát | Không quit khi chưa xả, tách shutdown Windows | Bảo toàn tệp đang ghi | Nghiêm trọng |
| 8 | KN-9, triển khai | Thiếu rào chắn truyền hoặc xóa nhầm | Thêm chiều, dry-run, sao lưu, kiểm tra xung đột | Hạn chế xóa lan hai phía | Nghiêm trọng |
| 9 | GUI 2.2, 2.4 | Token nằm trong URL mở Edge | Giữ mẫu cảnh báo, đề xuất ghép qua Tray | Tránh rò lịch sử, log và đối số | Nghiêm trọng |
| 10 | GUI 2.4, 4 | Tin cookie loopback và cho nhập token | Tách phiên, khóa nhập token, giới hạn API | Cookie không cách ly cổng | Nghiêm trọng |
| 11 | GUI 3.4–3.5 | Công tắc xóa lịch sử, hứa phục hồi | Gắn D1, khóa cờ, đòi bằng chứng | Tránh mất bản duy nhất | Nghiêm trọng |
| 12 | GUI 3.6 | ZIP chỉ che hai trường | Lọc theo danh sách cho phép, thử bí mật giả | URL và log cũng chứa bí mật | Nghiêm trọng |
| 13 | KN-2, A1 | Gộp mọi 404, tua nguồn thiếu kiểm tra | Tách điểm lỗi, so đích và nguồn | Tránh trùng hoặc ghi sai | Cao |
| 14 | KN-3, A2 | Suy retry vô hạn, giữ slot, trần 5 phút | Đánh dấu cần đo, thêm kiểm thử heap | Tài liệu mount và giả thuyết khác nhau | Cao |
| 15 | A1, A2 | Ánh xạ HTTP cứng, thiếu phục hồi pause | Tách quyền, khóa, quota và retry | Giữ tương thích, tránh kẹt hàng đợi | Cao |
| 16 | KN-10 | Gán 5xx và mốc 2027 cho Client ID | Sửa mốc tempauth, kiểm tra `Retry-After` | Tránh đổi OAuth sai nguyên nhân | Cao |
| 17 | B1 | Cam kết không cần Admin và luôn gia hạn | Tách consent, PKCE, scope hiện có | Phụ thuộc tenant và loại ứng dụng | Cao |
| 18 | KN-4 | Coi cleaner tắt nếu thiếu cờ | Ghi mặc định và điều kiện vượt trần | Tránh đầy đĩa, mất cache khi chuyển | Cao |
| 19 | KN-5, KN-7 | Kiểm tra ổ và giám sát rời rạc | Gộp, thêm đối chiếu ngoài VFS | Đọc cache có thể báo khỏe sai | Cao |
| 20 | C, health | Probe ghi cùng tên rồi xóa | Mô phỏng, tên riêng, xác minh quyền sở hữu | Tránh xóa nhầm, tăng phiên bản | Cao |
| 21 | KN-1, KN-9 | Hai vòng quản lý cạnh tranh | Gộp lịch, giữ riêng triệu chứng và chu kỳ | Tránh khởi động lại ngoài ý muốn | Cao |
| 22 | 1, 2.1 | Lẫn repo, binary, script và app đích | Tách hiện trạng, nguồn đo và đề xuất | Không coi bản vá đã triển khai | Cao |
| 23 | C, 4 | Cờ mới lẫn cờ chuẩn, RC ghi tắt | Tách cờ, sửa cú pháp, thêm thử tương thích | Tránh mount không khởi động | Cao |
| 24 | GUI 3.2, 4 | Retry thiếu ổ, nhầm expiry với resume | Ràng buộc phiên và ID, duyệt nhóm | Tránh tải trùng hoặc ghi nhầm | Cao |
| 25 | GUI 2.1, 4 | Đóng cửa sổ dễ lẫn Thoát | Tách Stop, Quit và thu gọn | Giữ upload khi đóng UI | Cao |
| 26 | GUI 3.3 | Hai địa chỉ callback, hứa vượt consent | Kiểm tra URI, giữ D2, bỏ hướng dẫn trích token | Đúng đăng ký và quyền tenant | Cao |
| 27 | GUI 2.3 | Mất SSE, nhiều cửa sổ, mẫu cũ | Một ticker, theo dõi độ mới từng ổ | Không báo khỏe giả hoặc tăng tải | Cao |
| 28 | 2.1 | Thiếu log gốc và quy tắc thống kê | Giữ số đo, không ngoại suy phần thiếu | Không đếm trùng thành sự cố | Vừa |
| 29 | KN-11, A3 | Quy lỗi chung cho thiếu BOM | Thử trình đọc trước, kiểm tra rotate | Giảm thay đổi lõi không cần thiết | Vừa |
| 30 | C, 4 | Thiếu chuẩn đo và bước quay lui | Thêm chỉ số, thứ tự và nghiệm thu | Đánh giá thay đổi theo từng ổ | Vừa |
| 31 | GUI 1.2 | Đánh giá thấp GUI có sẵn | Xác minh v1.74.0, giới hạn phạm vi phát triển | Tránh xây trùng chức năng | Vừa |
| 32 | GUI 2.2, 6 | Khẳng định Edge thoát và RAM cố định | Tách mục tiêu, đo theo PID | Phụ thuộc profile và chính sách | Vừa |
| 33 | GUI 3.1–3.2 | Suy chiều tốc độ và nguyên nhân HTTP | Ánh xạ RC, tách 401/403/423 | Hướng dẫn theo bằng chứng | Vừa |
| 34 | Toàn văn | Thuật ngữ chưa nhất quán, trùng mô tả | Chuẩn hóa VFS, liên kết KN với quy trình | Dễ truy vết mà giữ mã gốc | Thấp |
| 35 | GUI 5–6 | Trùng module, build và ca thử | Dùng lại 5.1, 6.1, thêm G01–G12 | Một lộ trình, không lặp lệnh build | Thấp |

# Phần 3. Nguồn đã tra

| # | Tiêu đề | URL | Ngày tra cứu | Dùng cho mục |
|---|---|---|---|---|
| 1 | rclone Changelog | <https://rclone.org/changelog/> | 12/12/2026 | 1, 5, 6 |
| 2 | Microsoft OneDrive | <https://rclone.org/onedrive/> | 12/12/2026 | 3–6, KN-2, 6, 10, 12, 13 |
| 3 | rclone mount | <https://rclone.org/commands/rclone_mount/> | 12/12/2026 | 1–6, VFS |
| 4 | Remote Control / API | <https://rclone.org/rc/> | 12/12/2026 | 2–6, RC |
| 5 | rclone Documentation | <https://rclone.org/docs/> | 12/12/2026 | 2–5, cấu hình, log |
| 6 | Global Flags | <https://rclone.org/flags/> | 12/12/2026 | 2, 5, tương thích |
| 7 | rclone version | <https://rclone.org/commands/rclone_version/> | 12/12/2026 | 2, 6 |
| 8 | rclone config file | <https://rclone.org/commands/rclone_config_file/> | 12/12/2026 | 2 |
| 9 | rclone config encryption | <https://rclone.org/commands/rclone_config_encryption/> | 12/12/2026 | 2, 4.2 |
| 10 | rclone rc | <https://rclone.org/commands/rclone_rc/> | 12/12/2026 | 2, 4.7 |
| 11 | Create upload session | <https://learn.microsoft.com/en-us/graph/api/driveitem-createuploadsession?view=graph-rest-1.0> | 12/12/2026 | 4.5 |
| 12 | Microsoft Graph throttling guidance | <https://learn.microsoft.com/en-us/graph/throttling> | 12/12/2026 | 4.6 |
| 13 | Avoid throttling in SharePoint Online | <https://learn.microsoft.com/en-us/sharepoint/dev/general-development/how-to-avoid-getting-throttled-or-blocked-in-sharepoint-online> | 12/12/2026 | 4.6, 5 |
| 14 | Microsoft Graph error responses | <https://learn.microsoft.com/en-us/graph/errors> | 12/12/2026 | 4.2, 4.6 |
| 15 | Delete a DriveItem | <https://learn.microsoft.com/en-us/graph/api/driveitem-delete?view=graph-rest-1.0> | 12/12/2026 | 4.1 |
| 16 | SHFileOperationW | <https://learn.microsoft.com/en-us/windows/win32/api/shellapi/nf-shellapi-shfileoperationw> | 12/12/2026 | 4.1 |
| 17 | SHFILEOPSTRUCTW | <https://learn.microsoft.com/en-us/windows/win32/api/shellapi/ns-shellapi-shfileopstructw> | 12/12/2026 | 4.1 |
| 18 | WM_QUERYENDSESSION | <https://learn.microsoft.com/en-us/windows/win32/shutdown/wm-queryendsession> | 12/12/2026 | 4.4 |
| 19 | Microsoft identity platform authorization code flow | <https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-auth-code-flow> | 12/12/2026 | 4.2 |
| 20 | Microsoft Entra error codes | <https://learn.microsoft.com/en-us/entra/identity-platform/reference-error-codes> | 12/12/2026 | 4.2 |
| 21 | Configure user consent | <https://learn.microsoft.com/en-us/entra/identity/enterprise-apps/configure-user-consent> | 12/12/2026 | 4.2 |
| 22 | Retirement of pre-authenticated URLs | <https://devblogs.microsoft.com/microsoft365dev/pre-authenticated-tempauth-urls-are-retiring-move-to-microsoft-entra-id-tokens-before-april-1-2027/> | 12/12/2026 | 4.2 |
| 23 | rclone check | <https://rclone.org/commands/rclone_check/> | 12/12/2026 | 4.3 |
| 24 | rclone copy | <https://rclone.org/commands/rclone_copy/> | 12/12/2026 | 2.3 |
| 25 | rclone sync | <https://rclone.org/commands/rclone_sync/> | 12/12/2026 | 2.3 |
| 26 | rclone move | <https://rclone.org/commands/rclone_move/> | 12/12/2026 | 2.3 |
| 27 | Bisync | <https://rclone.org/bisync/> | 12/12/2026 | 2.3, 4.8 |
| 28 | Get-Content, Windows PowerShell 5.1 | <https://learn.microsoft.com/en-us/powershell/module/microsoft.powershell.management/get-content?view=powershell-5.1> | 12/12/2026 | 4.9 |
| 29 | Address resources in OneDrive | <https://learn.microsoft.com/en-us/graph/onedrive-addressing-driveitems> | 12/12/2026 | 4.3 |
| 30 | rclone lsf | <https://rclone.org/commands/rclone_lsf/> | 12/12/2026 | 2, 4.7 |
| 31 | rclone config reconnect | <https://rclone.org/commands/rclone_config_reconnect/> | 12/12/2026 | 4.2 |
| 32 | rclone gui | <https://rclone.org/commands/rclone_gui/> | 12/12/2026 | 5.4 |
| 33 | rclone Web GUI | <https://rclone.org/gui/> | 12/12/2026 | 5.4 |
| 34 | Go · package embed | <https://pkg.go.dev/embed> | 12/12/2026 | 5.4 |
| 35 | Windows · Notification Area | <https://learn.microsoft.com/en-us/windows/win32/shell/notification-area> | 12/12/2026 | 5.5 |
| 36 | Windows · Shell_NotifyIconW | <https://learn.microsoft.com/en-us/windows/win32/api/shellapi/nf-shellapi-shell_notifyiconw> | 12/12/2026 | 5.5 |
| 37 | Windows · CreateMutexW | <https://learn.microsoft.com/en-us/windows/win32/api/synchapi/nf-synchapi-createmutexw> | 12/12/2026 | 5.5 |
| 38 | Edge · BackgroundModeEnabled | <https://learn.microsoft.com/en-us/deployedge/microsoft-edge-browser-policies/backgroundmodeenabled> | 12/12/2026 | 5.5, 6.4 |
| 39 | Edge · UserDataDir | <https://learn.microsoft.com/en-us/deployedge/microsoft-edge-browser-policies/userdatadir> | 12/12/2026 | 5.5 |
| 40 | RFC 6265 · HTTP State Management | <https://www.rfc-editor.org/rfc/rfc6265> | 12/12/2026 | 5.6 |
| 41 | OWASP Session Management Cheat Sheet | <https://cheatsheetseries.owasp.org/cheatsheets/Session_Management_Cheat_Sheet.html> | 12/12/2026 | 5.6 |
| 42 | OWASP CSRF Prevention Cheat Sheet | <https://cheatsheetseries.owasp.org/cheatsheets/Cross-Site_Request_Forgery_Prevention_Cheat_Sheet.html> | 12/12/2026 | 5.6 |
| 43 | Go · crypto/rand | <https://pkg.go.dev/crypto/rand> | 12/12/2026 | 5.6 |
| 44 | WHATWG HTML · Server-sent events | <https://html.spec.whatwg.org/multipage/server-sent-events.html> | 12/12/2026 | 5.7 |
| 45 | Microsoft Entra · Redirect URI restrictions | <https://learn.microsoft.com/en-us/entra/identity-platform/reply-url> | 12/12/2026 | 5.8 |
| 46 | RFC 8252 · OAuth 2.0 for Native Apps | <https://www.rfc-editor.org/rfc/rfc8252> | 12/12/2026 | 5.8 |
| 47 | Microsoft · File path length limits | <https://support.microsoft.com/en-us/onedrive/what-are-file-path-length-limits> | 12/12/2026 | 5.8 |
| 48 | Windows · KNOWNFOLDERID | <https://learn.microsoft.com/en-us/windows/win32/shell/knownfolderid> | 12/12/2026 | 5.8 |
| 49 | OWASP Logging Cheat Sheet | <https://cheatsheetseries.owasp.org/cheatsheets/Logging_Cheat_Sheet.html> | 12/12/2026 | 5.8 |

# Phần 4. Cần tôi quyết định / [cần bổ sung] / [chưa xác minh]

## 6 quyết định

| Mã | Câu hỏi | Lựa chọn | Mặc định đề xuất |
|---|---|---|---|
| D1 | Xử lý Delete trên bản chưa đồng bộ thế nào? | Chặn hoặc dùng Cách A đã kiểm thử | Chặn đến khi phục hồi đạt |
| D2 | Tenant cho phép luồng xác thực nào? | OAuth hiện có, PKCE được duyệt hoặc phiên được phép | OAuth hiện có, xin IT khi bị chặn |
| D3 | Phạm vi bỏ kiểm tra sau truyền? | Không bỏ hoặc chỉ ngoại lệ SharePoint tái hiện được | Giữ kiểm tra, thử trước khi đổi |
| D4 | Ba lần tạo phiên tính thế nào? | Ba lần tổng cộng hoặc ba lần tạo lại | Ba lần tổng cộng, gồm lần đầu |
| D5 | Cấp quyền cho cửa sổ Dashboard thế nào? | Ghép phiên qua Tray hoặc tạm chỉ dùng Tray | Xác nhận mã qua Tray, không truyền token trong URL |
| D6 | Khi Edge App Mode không khả dụng? | Trình duyệt mặc định hoặc chỉ dùng Tray | Trình duyệt nếu ghép phiên an toàn, nếu không dùng Tray |

## 6 nhóm thông tin [cần bổ sung]

- **B1 · Môi trường.** Windows/WinFsp bản nào, commit nào tương ứng từng binary, loại drive và cách xác thực thực tế của X:, Y: là gì? Cung cấp kết quả 2.1, tham số và lịch đã che bí mật.
- **B2 · Bằng chứng lỗi.** Khoảng đo, cách đếm, thao tác tái hiện và các dòng log đã che trước/sau từng lỗi là gì? Cần phân biệt tạo phiên, gửi chunk, ghi đè, xóa và dừng. Có trường hợp mất bản thực tế nào đã xác nhận không?
- **B3 · Bảo mật.** RC/Dashboard dùng xác thực gì, ai đọc được cấu hình/cache/log và cơ chế cấp mật khẩu cho tác vụ nền nào được IT chấp thuận?
- **B4 · Phục hồi.** Thư viện nào được phép thử, nơi sao lưu/staging ở đâu, còn bao nhiêu dung lượng và chính sách giữ phiên bản/thùng rác ra sao?
- **B5 · Nghiệm thu.** Có số đo tải, hạn mức được thông báo, ngưỡng chấp nhận, đường dẫn probe được phép và kết quả kiểm thử từng ổ nào?
- **B6 · GUI Windows.** Máy đích dùng Edge phiên bản nào, có hạn chế profile hoặc chạy nền không? Cần URL thùng rác đúng từng ổ, thời hạn phiên Dashboard, kết quả kiểm thử mở thư mục/xuất ZIP và số đo RAM, CPU, kích thước UI theo 6.4. Không gửi URL có token.

## Điểm [chưa xác minh] cần kiểm thử trong các nhóm trên

- **B1–B2.** So mã đúng commit với `v1.76.1`, lần dấu `File.Remove`, `uploadFragment`, `shouldRetry`, `WriteBack.upload()` và `cleaner` bằng mock. Đo thời gian retry và mức chiếm slot. Không suy hành vi từ nhãn `v1.77.0`.
- **B1–B3.** Kiểm tra trợ giúp binary, phản hồi RC, script `-DryRun`, mức `WARNING`, BOM/Notepad và PKCE theo 4.2, 4.9, 5.2. Chưa xác nhận các thành phần đề xuất đã tồn tại.
- **B4–B5.** Chạy ma trận 6.2 trên dữ liệu mẫu, thử khôi phục và ghi nhận kết quả trước khi cho phép ghi thật.
- **B6.** Xác minh Edge App Mode, profile riêng, kích thước cửa sổ, cách mở thùng rác, tài nguyên nhúng và khả năng chạy nền bằng các ca 6.4. Chưa có bằng chứng GUI hay API winmgr đã được triển khai.
