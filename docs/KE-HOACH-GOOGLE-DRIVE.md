# rClone Cloud Drive — Kiểm tra hiện trạng và kế hoạch Google Drive

Mốc kiểm tra ngày 26/12/2026 trên Linux amd64, nhánh `master`, commit `c36ccd605`.

**Quyết định đề xuất** là tiếp tục thử nghiệm bằng dữ liệu mẫu. Chưa phát hành rộng rãi chế độ ghi Google Drive. Hai tình huống cần xử lý trước là đăng nhập lại khi đang tải tệp và xóa cache khi không xác định được tệp nào chưa đồng bộ.

## 1. Bằng chứng tại mốc kiểm tra

| Phạm vi | Kết quả | Giới hạn |
| --- | --- | --- |
| Biên dịch `cmd/winmgr` | Linux amd64 và Windows amd64 đều thành công với `CGO_ENABLED=0`. | Windows được biên dịch chéo từ Linux. Chưa chạy bộ cài, WinFsp hoặc ổ FUSE thật. Môi trường kiểm tra thiếu `/dev/fuse`. |
| Bộ kiểm thử `cmd/winmgr` trên Linux | Một ca thất bại, `TestExecuteShareLinkBlocksGoogleDrive` | Đường dẫn tạm Linux không có ký tự ổ. Hàm xử lý dừng trước khi kiểm tra nhà cung cấp. Chưa kết luận về Windows. |
| Kiểm tra mã và giao diện | `go vet ./cmd/winmgr` và `node --check` trên hai tệp JS đạt. Hai ngôn ngữ đều có 402 khóa với biến tương ứng. 390 khóa được tham chiếu trực tiếp và 174 ID đều có khai báo. | Kiểm tra tĩnh chưa xác nhận thao tác bấm, bố cục và chất lượng bản dịch. |
| Google qua máy chủ giả lập | Đổi mã OAuth với PKCE, tự gắn My Drive bằng tiến trình giả, lấy danh sách Shared Drives, duyệt thư mục, gắn thư mục con chỉ đọc, chặn gắn trùng và ngắt sau khi hết bận đều hoạt động trong ca thử. | Phép thử bổ sung dùng Go overlay tạm, bỏ thao tác GTK và tháo ổ hệ thống. Chưa chạy trình duyệt với tài khoản thật hoặc đọc ghi qua FUSE/WinFsp. |
| Các backend | `go test` cho `backend/drive`, `backend/onedrive` và `backend/mega` trả về thành công với `RCLONE_CONFIG=/notfound`. Ba kiểm thử trong `third_party/go-mega/fingerprint_test.go` đạt. | Ca tích hợp cần remote thật không được tính là nghiệm thu. Riêng `backend/mega` chỉ có điểm vào kiểm thử tích hợp. |

Các thử nghiệm dùng Go 1.26.12, cấu hình rclone trống và dữ liệu giả. Đã hoàn tác các dấu trang GTK và thư mục trống do phép thử tạo ra. Các phép thử bổ sung bên ngoài kho cần được chuyển thành kiểm thử hồi quy trong bước 1 và 2. Chưa có số đo tốc độ, tỉ lệ lỗi hay độ ổn định dài hạn trên dịch vụ thật.

## 2. Những điểm quyết định thứ tự sửa

| Mức | Bằng chứng và hệ quả | Nơi kiểm tra |
| --- | --- | --- |
| P0 | Với `uploadsQueued=1`, ngắt tài khoản thông thường bị chặn. Đăng nhập lại cùng tài khoản vẫn phát **một** lệnh `core/quit`. Lỗi ghi cấu hình, dừng và khởi động lại từng ổ bị bỏ qua. Có thể gián đoạn ghi và báo thành công dù ổ chưa phục hồi. | [CompleteGoogleDriveOAuth](../cmd/winmgr/gdrive_provider.go#L874), [StopMount](../cmd/winmgr/manager.go#L517) |
| P0 | Khi có dữ liệu nhưng JSON trong `vfsMeta` hỏng, hàm cứu tệp trả về 0 tệp và không báo lỗi. Nhánh xóa ổ có thể tiếp tục xóa cache. Chưa quan sát mất dữ liệu trên ổ thật. | [RemoveMount](../cmd/winmgr/manager.go#L2015), [QuarantineDirtyCache](../cmd/winmgr/manager.go#L2095) |
| P0 | Đọc mã cho thấy khi truy vấn `vfs/stats` lỗi, thao tác dừng vẫn có thể gọi `core/quit`. Ngắt tài khoản kiểm tra và dừng lần lượt nên ổ đầu có thể đã dừng khi ổ sau báo bận. | [DisconnectGoogleDrive](../cmd/winmgr/gdrive_provider.go#L1100), [ShutdownAll](../cmd/winmgr/manager.go#L1003) |
| P1 | Thẻ ổ chọn đúng Google. Nút đầu trang và thông báo gọi hàm thiếu `provider`, máy chủ mặc định OneDrive. Một người dùng có thể bị đưa sang đăng nhập Microsoft. | [Đầu trang](../cmd/winmgr/ui/app.js#L755), [thẻ ổ](../cmd/winmgr/ui/app.js#L977), [thông báo](../cmd/winmgr/ui/app.js#L1204), [giá trị mặc định](../cmd/winmgr/auth_browser.go#L250) |
| P1 | Giao diện kết luận thư mục trống ngay khi trang đầu rỗng, kể cả khi còn `nextPageToken`. Chưa xử lý `incompleteSearch`. | [Bộ chọn thư mục](../cmd/winmgr/ui/app.js#L3103) |
| P1 | Bài mang tên `TestWebUIGoogleDriveOAuthDiscoverAndMountAPIs` dùng Microsoft Graph, OneDrive và SharePoint. Bộ kiểm thử trên Linux còn tạo thư mục ký tự ổ và dấu trang GTK thật. | [WebUI test](../cmd/winmgr/webui_test.go#L264), [Linux](../cmd/winmgr/platform_linux.go#L46), [test chia sẻ](../cmd/winmgr/gdrive_provider_test.go#L217) |
| P2 | README chủ yếu mô tả Microsoft. Kiểm tra trước cài đặt còn thiếu hai cờ bắt buộc khi ghi Google. | [README](../README.md), [pilot-verify.ps1](../cmd/winmgr/scripts/pilot-verify.ps1#L23), [BuildMountArgs](../cmd/winmgr/config.go#L394) |

P0 chặn dùng với dữ liệu quan trọng. P1 cần đạt trước thử nghiệm có người dùng. P2 cần hoàn tất trước phổ biến bản cài. Đây là mức ưu tiên đề xuất cho dự án.

## 3. Kế hoạch theo thứ tự thực hiện

### Bước 1 — Tạo bộ kiểm thử phản ánh đúng hành vi

- Tách phần kiểm tra nhà cung cấp khỏi giả định đường dẫn Windows. Kiểm tra quy tắc chặn chia sẻ Google trên cả hai nền tảng và kiểm tra tích hợp đường dẫn Explorer trên Windows. Giữ nguyên phạm vi chia sẻ OneDrive hiện có.
- Đặt tên đúng cho ca Microsoft. Thêm ca Google trong [webui_test.go](../cmd/winmgr/webui_test.go) dùng dashboard đã ghép nối, OAuth giả, Drive API giả và RC giả. Bao phủ đăng nhập, callback, trạng thái, khám phá, duyệt, gắn và ngắt qua HTTP. Kiểm tra từ chối yêu cầu ghi thiếu phiên, CSRF hoặc khóa chống gửi lặp.
- Cô lập thư mục, dấu trang và thao tác hệ thống trong fixture. Viết ca tái hiện P0 trước khi sửa. Dùng [manager_test.go](../cmd/winmgr/manager_test.go) và [gdrive_provider_test.go](../cmd/winmgr/gdrive_provider_test.go) hiện có.

**Đạt khi** ca Google thực sự gửi `provider=gdrive` và gọi các endpoint `/api/gdrive/*`. Các ca P0 phải thất bại đúng lý do trên mã cũ. Chạy lại hai lần không tạo dấu trang, thư mục ổ hoặc tiến trình ngoài môi trường thử.

### Bước 2 — Bảo toàn dữ liệu khi đăng nhập lại, dừng và xóa ổ

1. Lấy trạng thái mới của mọi ổ liên quan trước khi dừng ổ đầu tiên. Phân biệt đang ghi, đang tải, chờ, tạm dừng, mất RC và đã dừng. Kiểm tra lại khi chuẩn bị tháo để phát hiện thao tác ghi mới.
2. Khi cần đăng nhập để tải tiếp, lưu phiên mới an toàn, giữ hàng đợi và cache. Nếu phải khởi động lại, chỉ thực hiện sau khi xác nhận có thể phục hồi. Không chờ vô hạn một hàng đợi đang thiếu quyền. Báo riêng kết quả đăng nhập và kết quả khôi phục từng ổ.
3. Nếu không đọc được metadata, thiếu tệp dữ liệu, không đủ dung lượng hoặc sao chép lỗi, giữ nguyên nguồn và đường dẫn phục hồi. Kiểm tra bản sao trước khi xóa. Chỉ xóa thông tin tài khoản khi mọi ổ liên quan đã xử lý xong. Báo lỗi ghi, xóa cấu hình và cho phép thử lại.
4. Kiểm tra riêng dừng một ổ, dừng tất cả, ngắt tài khoản, thoát ứng dụng và cập nhật. Dừng tạm không xóa tài khoản. Không tự bật lại ổ đã chủ động dừng trước khi đăng nhập lại.

**Đạt khi** với hai ổ A và B, B bận hoặc không xác định được trạng thái thì không ngắt một phần tài khoản. Khi thử lại sau phục hồi, tất cả tệp mẫu khớp nội dung, mỗi tệp chỉ xuất hiện một lần. Không có lệnh dừng cưỡng bức ngầm, xóa cache chưa xác minh hoặc báo thành công sai. Các ca P0 ở bước 1 đều qua.

### Bước 3 — Hoàn thiện đăng nhập và nhiều tài khoản

- Dùng chung một hàm chọn nhà cung cấp cho nút đầu trang, thẻ ổ và thông báo. Truyền đúng `account_id` Google khi đăng nhập lại. Kiểm tra thêm nút tại trang tài khoản, với cả tiếng Việt và tiếng Anh.
- Bản thử dùng OAuth client loại Desktop của người thử. Hai giá trị mặc định trong [auth_browser.go](../cmd/winmgr/auth_browser.go#L33) đang trống. Hướng dẫn bật Drive API, tạo client, chọn tài khoản thử và cấp quyền. Giữ trình duyệt hệ thống, PKCE S256, cổng loopback ngẫu nhiên và yêu cầu truy cập ngoại tuyến theo [hướng dẫn ứng dụng Desktop của Google](https://developers.google.com/identity/protocols/oauth2/native-app).
- Bản phát hành dùng client chung cần xác định đối tượng phân phối và hoàn tất xác minh áp dụng trước khi mở công khai. Quyền `drive` hiện tại thuộc nhóm hạn chế. `drive.file` chỉ bao phủ các tệp được cấp cho ứng dụng, không đáp ứng trực tiếp việc gắn toàn bộ ổ. Xem [phạm vi quyền Drive](https://developers.google.com/workspace/drive/api/guides/api-specific-auth).
- Kiểm tra tài khoản A và B, đổi nhầm tài khoản, hủy, từ chối quyền, thiếu refresh token, thu hồi quyền, mở trình duyệt lỗi và khởi động lại ứng dụng. Kiểm tra đồng thời việc làm mới token và đăng nhập lại. Không để phiên cũ ghi đè phiên mới.

**Đạt khi** mọi nút mở đúng nhà cung cấp, không tạo ổ trùng, không đổi tài khoản ngoài ý muốn. Sau một lần làm mới token và một lần khởi động lại, tài khoản truy cập được đúng ổ. Token, mã OAuth và client secret không xuất hiện trong phản hồi trạng thái, log hoặc ZIP chẩn đoán.

### Bước 4 — Duyệt và chọn phạm vi gắn ổ

- Giữ luồng tự gắn My Drive hiện có cho cấu hình cũ. Với tài khoản mới, đề xuất cho chọn gắn cả ổ hoặc chỉ thư mục trước khi gắn. Lý do là nếu My Drive đã gắn cho phép ghi, hiện mọi đích bổ sung cùng Drive đều chuyển sang chỉ đọc, kể cả hai thư mục khác nhánh.
- Xử lý trang trống còn mã trang tiếp, kết quả chưa đầy đủ, tải thêm bị lỗi và đổi tài khoản khi truy vấn cũ chưa xong. Không dùng kết quả trả về muộn của A để hiển thị cho B. Khi Shared Drives lỗi, vẫn cho dùng My Drive.
- Với Shared Drive, kiểm tra đúng ID và quyền truy cập trước khi gắn, kể cả gắn cả ổ. Kiểm tra `corpora=drive`, `driveId`, `includeItemsFromAllDrives` và `supportsAllDrives` theo [hướng dẫn Shared Drives](https://developers.google.com/workspace/drive/api/guides/enable-shareddrives). Phân biệt Shared Drives với mục “Được chia sẻ với tôi”.
- Chặn gắn cùng đích hai lần. Giữ chính sách chỉ đọc khi chưa chứng minh được hai cây tách biệt. Hiển thị lý do trước khi gắn. Thử quyền người xem, người sửa và trường hợp quyền bị rút giữa chừng.

**Đạt khi** bộ mẫu 205 thư mục trên 3 trang hiển thị đủ 205 ID duy nhất. Ca riêng có trang đầu rỗng vẫn đến được trang sau. Chọn hai tên trùng ở hai ổ luôn đi đúng ID. Từ chối lối tắt, mục trong thùng rác và thư mục sai ổ. Không tạo hai ổ ghi chồng phạm vi.

### Bước 5 — Nghiệm thu đọc, ghi và phục hồi trên ổ thật

Chạy trên Windows 10/11 với WinFsp và Linux Mint/Ubuntu với FUSE3. Dùng tài khoản cá nhân và tài khoản Workspace có Shared Drive thử nghiệm. Đặt toàn bộ dữ liệu thử vào thư mục riêng. Bắt đầu bằng chỉ đọc rồi mới thử ghi sau khi bước 2 đạt.

| Ca | Cách thử | Điều kiện đạt |
| --- | --- | --- |
| Đọc và ghi | Tạo tệp 0 byte, 1 KiB, 10 MiB, 256 MiB, tên Việt có dấu, dấu nháy, hai tên giống nhau ở khác thư mục. Đổi tên, di chuyển, đóng tệp rồi tải lại từ dịch vụ qua kết nối độc lập. | Danh sách, kích thước và SHA-256 từng tệp nhị phân khớp. Không dùng bản đọc từ cache làm đối chứng. |
| Google Docs, Sheets, Slides | Mở bản gốc trên web, đọc tệp xuất qua ổ, thử lưu bản chỉnh sửa trong thư mục mẫu. | Ghi rõ định dạng xuất, hành vi lưu và giới hạn. Không thay thế âm thầm tài liệu gốc. |
| Mất mạng và hết quyền | Ngắt mạng khi tải tệp lớn, thử ngủ và đánh thức máy, thu hồi quyền rồi cấp lại. | Mỗi tệp còn trong hàng đợi hoặc có bản cứu đọc được. Sau phục hồi chỉ có một bản đúng nội dung trên đám mây. |
| Chỉnh sửa đồng thời | Sửa cùng tệp từ hai máy khi một máy mất mạng, sau đó kết nối lại. | Có thể lấy lại cả hai nội dung. Giao diện chỉ rõ bản xung đột. |
| Xóa và khôi phục | Xóa tệp thử từ ổ cá nhân, ổ dùng chung và ổ chỉ đọc. Kiểm tra thùng rác theo quyền thực tế rồi phục hồi. | Không xóa vĩnh viễn ngoài ý muốn. Ổ chỉ đọc từ chối thay đổi. Không hứa có hai bản cứu nếu chưa kiểm chứng. |
| Giới hạn và lỗi API | Giả lập 403 do quyền, 403 do giới hạn tốc độ, 404, 429, 5xx, đầy ổ cục bộ và hết dung lượng Google. | Lỗi quyền không lặp vô hạn. Truy vấn danh sách thử tối đa 4 lần theo mã hiện tại với khoảng chờ tăng dần cho lỗi tạm thời. Không làm mất tệp chưa tải. [Tra cứu lỗi Drive](https://developers.google.com/workspace/drive/api/guides/handle-errors). |
| Nhiều dịch vụ | Chạy Google, OneDrive, SharePoint và MEGA cùng lúc. Dừng riêng từng ổ, dừng tất cả, bật lại và ngắt một tài khoản Google. | Mỗi ổ có cache và cổng RC riêng. Dừng riêng không ảnh hưởng ổ khác. Bật tất cả chỉ bật ổ được cấu hình cho phép. Ngắt A không xóa cấu hình của B. |

**Đạt khi** từng ô áp dụng có kết quả trên cả hai nền tảng, ghi rõ phiên bản hệ điều hành, binary, quyền tài khoản, thao tác, thời gian và bằng chứng đã che thông tin cá nhân. Ca chưa chạy ghi “chưa kiểm chứng”.

### Bước 6 — Đóng gói và kiểm tra nâng cấp

- Xây dựng cùng phiên bản lõi rclone và winmgr bằng [script Windows](../bin/build_windows_installer.ps1) và [script Linux](../bin/build_linux_deb.ps1). Chạy bản cài trong hồ sơ người dùng sạch rồi nâng cấp từ bản đang dùng có sẵn ổ Microsoft và MEGA.
- Bổ sung kiểm tra `--drive-use-trash` và `--vfs-conflict-strategy` vào quy trình thử bản cài. Cùng với `--vfs-recycle-bin`, đây là ba cờ mà winmgr kiểm tra trước khi gắn Google cho phép ghi. Thử cả binary thiếu từng cờ. Kiểm tra cấu hình thực tế bật thùng rác, không chỉ kiểm tra sự tồn tại của cờ.
- Cập nhật README ở phần Cloud Drive với các bước đăng nhập, xác định chế độ chỉ đọc, xử lý tệp chờ, phân biệt dừng ổ và xóa tài khoản. Ghi rõ lệnh tạo liên kết kiểu OneDrive đang bị chặn với Google. Chia sẻ Google qua giao diện riêng là hạng mục sau, tách khỏi việc gắn ổ.
- Soát lại các thay đổi giao diện theo [quy ước Việt–Anh](../.agents/skills/winmgr-ui-i18n/SKILL.md). Đổi ngôn ngữ ngay khi đang hiện lỗi, đang chọn thư mục và khi ứng dụng có nhiều tài khoản.

**Đạt khi** cài mới, cập nhật và mở lại giữ đúng ổ, tên, thứ tự, trạng thái chỉ đọc và tài khoản. Bản thiếu cờ không được ghi. Không phát hành nếu bản cài khác hành vi với binary đã kiểm thử.

### Bước 7 — Thử nghiệm giới hạn và quyết định phát hành

Các ngưỡng dưới đây là đề xuất ban đầu, chưa phải số liệu đã đạt.

| Mốc | Điều kiện chuyển bước |
| --- | --- |
| Thử nội bộ | Đã đóng P0 và P1. Kiểm thử tự động trên Linux và Windows đạt. Xác minh tối thiểu một tài khoản cá nhân và một Shared Drive thực. |
| Thử liên tục | Trên mỗi hệ điều hành, chạy 24 giờ, 20 chu kỳ gắn/tháo, 3 lần mất mạng và ít nhất 1 lần cấp lại quyền. Không mất, ghi đè âm thầm, nhân đôi tệp hoặc phát sinh tiến trình mồ côi. |
| Mở rộng | Theo dõi 7 ngày. Ghi số lỗi trên 100 lần tải, số lần phải can thiệp, thời gian gắn, thời gian tải danh sách và thời gian xả hàng đợi. So với cùng máy, mạng và dữ liệu ở bản trước cho các dịch vụ cũ. Lập mốc đầu cho Google. |
| Dừng và quay lui | Dừng triển khai ngay nếu mất dữ liệu, gắn nhầm tài khoản, lộ thông tin đăng nhập hoặc không phục hồi được hàng đợi. Giữ nguyên cache, metadata và cấu hình. Chỉ hạ phiên bản sau khi đã lưu bản cứu và xác minh khả năng đọc cấu hình của bản cũ. Nếu bản cũ không hỗ trợ Google, giữ ổ Google tạm dừng và khôi phục các dịch vụ còn lại. |

## 4. Kiểm tra lặp lại

Chạy tại thư mục gốc trong môi trường thử cô lập, không dùng hồ sơ desktop đang làm việc. Các lệnh dưới đây là bộ kiểm tra đề xuất cho từng thay đổi. Kiểm thử race và nghiệm thu thực tế vẫn cần chạy trước khi phát hành.

```bash
RCLONE_CONFIG=/notfound go test -count=1 ./cmd/winmgr ./backend/drive ./backend/onedrive ./backend/mega
RCLONE_CONFIG=/notfound go test -race -count=1 ./cmd/winmgr
go vet ./cmd/winmgr
go -C third_party/go-mega test -count=1 -run 'Test(Serialize64RoundTrip|FingerprintCollectorMatchesDirectAcrossChunkBoundaries|FileAttrPreservesFingerprintAndExtra)$' .
node --check cmd/winmgr/ui/app.js
node --check cmd/winmgr/ui/i18n.js
```

Mỗi lần nghiệm thu ghi một dòng theo mẫu sau. Tách kết quả giả lập và tài khoản thật thành hai dòng riêng.

| Mã ca | Commit và nền tảng | Loại tài khoản, quyền | Dữ liệu đầu vào | Kỳ vọng | Thực tế | Bằng chứng | Kết luận |
| --- | --- | --- | --- | --- | --- | --- | --- |
| GD-02A | c36ccd605, Linux amd64 | Google giả lập | 1 tệp chờ tải, đăng nhập lại | Giữ ổ đến khi có thể phục hồi an toàn | Gửi 1 lệnh dừng khi còn tệp chờ | RC giả ghi nhận `core/quit` | Chưa đạt |
| GD-01..06 | HEAD (working tree), Linux amd64 | Google/OneDrive giả lập | Bước 1–4 & mã/tài liệu Bước 6 (`StopMount`, `QuarantineDirtyCache`, `CompleteGoogleDriveOAuth`, `DisconnectGoogleDrive`, WebUI `provider=gdrive`, UI `reauthMount` + `i18n`, phân trang 205 thư mục/trang đầu rỗng/`incompleteSearch`, `pilot-verify.ps1`, `README.md`) | Toàn bộ kiểm thử tự động, `go vet`, `node --check`, đồng bộ song ngữ và build chéo Linux/Windows amd64 đạt | Tất cả đạt; riêng `cmd/winmgr` đã pass cả `-race` ở Bước 2 | `cmd/winmgr` (`16.912s`), `backend/drive` (`0.061s`), `backend/onedrive` (`0.321s`), `backend/mega` (`0.014s`), `go-mega` (`0.011s`), `i18n OK: 408 keys`, build Linux/Windows amd64 | Đạt (giả lập) |
| GD-05/07 | HEAD (working tree) | Tài khoản Google cá nhân & Workspace thật | Nghiệm thu ổ thật Windows WinFsp / Linux FUSE3, chạy liên tục 24h & theo dõi 7 ngày | Không mất dữ liệu, không ghi đè âm thầm, đủ kiểm chứng đa nền tảng | Chưa chạy trong sandbox (thiếu tài khoản thật, `/dev/fuse` và máy Windows) | Cần thực hiện ngoài môi trường CI | Chưa kiểm chứng |
