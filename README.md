<!-- markdownlint-disable-next-line first-line-heading no-inline-html -->
<p align="center">
  <img src="graphics/logo/logo_symbol/logo_symbol_color_128px.png" width="92" alt="rClone Cloud Drive logo">
</p>

<h1 align="center">rClone Cloud Drive</h1>

<p align="center">
  Ứng dụng gắn &amp; đồng bộ <strong>OneDrive Cá nhân, OneDrive Doanh nghiệp &amp; SharePoint Online</strong> thành ổ đĩa cục bộ trực tiếp trên <strong>Windows 10/11</strong> và <strong>Linux Mint / Ubuntu</strong> — giao diện trực quan dành cho mọi người dùng, không cần gõ dòng lệnh.
</p>

<p align="center">
  <a href="https://github.com/nguyenmanhmhs-sketch/rclone/releases/latest"><strong>⬇ Tải bản cài đặt mới nhất (GitHub Releases)</strong></a> ·
  <a href="#vì-sao-cần-rclone-cloud-drive">Vấn đề &amp; So sánh</a> ·
  <a href="#tính-năng-cốt-lõi">Tính năng cốt lõi</a> ·
  <a href="#cài-đặt-nhanh">Cài đặt nhanh</a> ·
  <a href="#hướng-dẫn-sử-dụng">Hướng dẫn sử dụng</a> ·
  <a href="#lưu-ý--giới-hạn-cần-biết">Lưu ý &amp; Giới hạn</a>
</p>

---

## Vì sao cần rClone Cloud Drive?

Nếu bạn đang quản lý cùng lúc **OneDrive Cá nhân**, **OneDrive Doanh nghiệp** và các thư viện **SharePoint Online**, cả ứng dụng OneDrive mặc định của Microsoft lẫn `rclone` dòng lệnh gốc đều có những bất tiện lớn:

### 1. Khó khăn của App OneDrive mặc định (Microsoft)
- **Không hỗ trợ Linux**: Người dùng Ubuntu / Linux Mint không có app OneDrive chính chủ.
- **Gò bó đa tài khoản & SharePoint**: Khó gắn nhiều tài khoản cá nhân song song hoặc tách riêng từng thư viện SharePoint / thư mục con thành các ổ đĩa riêng (`X:`, `Y:`, `Z:`...).
- **Nặng máy & khó kiểm soát ổ**: Kho SharePoint lớn (hàng trăm GB – nhiều TB) dễ làm đầy ổ `C:`, thiếu quyền sắp xếp ưu tiên, ẩn ổ ít dùng hoặc cố định chữ cái ổ theo ý muốn.

### 2. Lỗi & thiếu sót khi dùng `rclone mount` gốc trực tiếp
Từ thực tế vận hành `rclone` trên Windows, bản CLI gốc thiếu lớp điều khiển khiến người dùng thường gặp:
- **Phải dùng dòng lệnh & nhiều script rời rạc**: Tự viết config, tự nhớ cờ VFS, không có giao diện theo dõi tệp đang tải lên hay lỗi đồng bộ.
- **Upload session chết bị kẹt vĩnh viễn**: Khi mạng chập chờn hoặc mất phiên trên SharePoint (`upload session was not found`), `rclone` gốc lặp thử lại mãi trên cùng URL đã hỏng khiến hàng đợi bị treo hàng chục lần mà không tự xin lại session mới.
- **Không phân biệt lỗi & khó theo dõi**: Đánh đồng lỗi mạng tạm thời (`5xx`) với lỗi bị người khác khóa tệp (`423 LOCKED`) hoặc hết hạn đăng nhập; kiểm tra ổ đơn thuần (`Test-Path`) không phát hiện được trạng thái *"còn chữ cái ổ nhưng mất kết nối bên trong"*; log tên tệp tiếng Việt trên Windows bị lỗi font chữ (mojibake).
- **Rủi ro phình cache & mất dữ liệu khi tắt nóng**: Quên giới hạn bộ nhớ đệm dễ gây tràn ổ `C:`; dừng tiến trình đột ngột làm dở session tải lên; mặc định xóa tệp không tự giữ bản sao vào **Thùng rác Windows**; chưa có cơ chế tắt kiểm tra sai lệch kích thước riêng cho SharePoint (vì SharePoint tự cập nhật lại thuộc tính file Office sau khi tải lên).

### 3. Cách rClone Cloud Drive giải quyết
**rClone Cloud Drive** gom toàn bộ thành **một ứng dụng duy nhất có giao diện đồ họa**, xử lý sẵn tất cả điểm nghẽn trên:
- Tự khởi tạo bộ nhớ đệm có giới hạn dung lượng & tự dọn tệp cũ, tự bật giữ bản sao vào **Thùng rác hệ thống + Thùng rác Microsoft**, sửa encoding log UTF-8 tiếng Việt.
- Phân loại lỗi rõ ràng (tạm thời / hết hạn phiên / tệp đang bị khóa), hàng đợi quan sát trực quan và chờ xả hết tệp đang tải trước khi thoát ứng dụng.
- Thăm dò sức khỏe ổ theo thời gian thực qua API cục bộ (`--rc`), tự đồng bộ trạng thái ra giao diện và biểu tượng khay hệ thống.

---

## Tính năng cốt lõi

- **Gắn OneDrive & SharePoint thành ổ đĩa thật**:
  - Hỗ trợ đồng thời nhiều tài khoản Microsoft (**OneDrive Cá nhân `@outlook/gmail/live`** và **OneDrive Doanh nghiệp / SharePoint Online**).
  - Duyệt cây thư viện SharePoint và gắn toàn bộ thư viện hoặc chỉ **1 thư mục con** bạn cần.
  - Trên Windows gắn cố định ký tự ổ (`D:` – `Z:`, ví dụ `X:`, `Y:`, `Z:`); trên Linux Mint / Ubuntu gắn vào thư mục `~/CloudDrive/...` và tự ghim lên thanh bên trái trình quản lý tệp (*Nemo / Files*).
- **Quản lý ổ đĩa linh hoạt theo thói quen cá nhân**:
  - Sắp xếp thứ tự ưu tiên ổ đĩa (**Lên / Xuống** `↑` `↓`), **Ẩn** các ổ ít dùng (vẫn chạy nền bình thường), và **Đổi tên hiển thị** tùy thích.
  - Bấm trực tiếp vào thẻ ổ đĩa để mở nhanh trình duyệt tệp hệ thống, theo dõi thanh dung lượng lưu trữ và nhật ký đồng bộ gần đây (*Vừa đồng bộ xong / Tệp đang chờ*).
- **An toàn dữ liệu 2 lớp**:
  - Xóa tệp trên ổ đám mây mặc định đưa vào **Thùng rác Windows / Linux** đồng thời giữ bản sao trên **Thùng rác Online** của Microsoft (tắt hoàn toàn xóa vĩnh viễn ngoài ý muốn).
  - Tự động chờ xả hàng đợi tải lên trước khi tạm tháo ổ hoặc thoát ứng dụng.
- **Tích hợp tiện ích & Song ngữ Việt / Anh**:
  - Menu chuột phải trong Windows Explorer để lấy **liên kết chia sẻ OneDrive/SharePoint** nhanh (Chỉ xem / Cho phép sửa / Công khai) và **Xóa an toàn**.
  - Chuyển đổi giao diện **Tiếng Việt / English** và chế độ **Sáng / Tối** ngay trên thanh trên cùng.
- **Tự động kiểm tra & cập nhật trọn gói**: Tự kiểm tra bản phát hành mới từ GitHub Releases, đối chiếu `SHA256SUMS.txt` và nâng cấp giữ nguyên toàn bộ tài khoản cùng danh sách ổ đĩa đã gắn.

---

## Cài đặt nhanh

Tải bản cài đặt mới nhất tại trang **[GitHub Releases](https://github.com/nguyenmanhmhs-sketch/rclone/releases/latest)**:

### 1. Windows 10 / 11 (x64)
1. Tải tệp **`rClone.Cloud.Drive.Setup.exe`**.
2. Nhấp đúp để chạy và bấm **Cài đặt ngay**.
   - Bộ cài đã đóng gói sẵn `rClone Cloud Drive`, nhân đồng bộ và trình cài đặt **WinFsp**. Nếu máy chưa có WinFsp, bộ cài sẽ xin quyền Admin (UAC) 1 lần để tự cài ngầm.
   - Nếu nâng cấp từ bản cũ, toàn bộ tài khoản Microsoft và ký tự ổ đĩa (`X:`, `Y:`, `Z:`...) được giữ nguyên 100%.

### 2. Linux Mint / Ubuntu (x64)
1. Tải tệp **`rclone-cloud-drive_1.0.0_amd64.deb`** (hoặc bản mới hơn).
2. **Nhấp đúp trực tiếp** vào file `.deb` để mở bằng *Software Install / GDebi / App Center* rồi bấm **Install** (hoặc chạy `sudo apt install ./rclone-cloud-drive_*_amd64.deb`).
3. Hệ thống tự cài đủ phụ thuộc `fuse3`, tạo biểu tượng **rClone Cloud Drive** trong Menu Ứng dụng và tự khởi động nền khi đăng nhập.

---

## Hướng dẫn sử dụng

1. **Đăng nhập tài khoản Microsoft**:
   - Mở **rClone Cloud Drive** → vào mục **Ổ đĩa & SharePoint** → bấm **+ Thêm tài khoản Microsoft**.
   - Trình duyệt tự mở trang đăng nhập chính thức của Microsoft (hỗ trợ cả tài khoản cá nhân lẫn doanh nghiệp). Chọn tài khoản & cấp quyền xong, quay lại ứng dụng sẽ tự hiện danh sách ổ đĩa và SharePoint bạn có quyền truy cập.
2. **Gắn ổ đĩa làm việc**:
   - Bấm **+ Gắn làm ổ đĩa** (hoặc **Xem thư viện tài liệu** với trang SharePoint, hoặc **Chọn thư mục con**).
   - Ứng dụng tự chọn sẵn chữ cái ổ còn trống trên Windows (hoặc thư mục `~/CloudDrive/...` trên Linux) và bật ổ ngay lập tức.
3. **Tùy chỉnh theo nhu cầu**:
   - Trên **Trang chủ**, bấm nút **Đổi chữ cái** (Windows) để gán cố định chữ cái `D:`–`Z:` vĩnh viễn tới khi bạn muốn đổi.
   - Dùng các nút **`↑` / `↓` / `Ẩn` / `Đổi tên`** để sắp xếp và cá nhân hóa danh sách ổ đĩa; bấm vào thẻ ổ đĩa hoặc nút **Mở** để duyệt tệp.
4. **Cập nhật phiên bản mới**:
   - Khi có bản mới trên GitHub Releases, thanh thông báo sẽ xuất hiện ở Trang chủ (hoặc vào **Cài đặt ⚙ → Kiểm tra & Cập nhật ứng dụng**) để bấm tải và nâng cấp trọn gói.

---

## Lưu ý & Giới hạn cần biết

- **Giới hạn kiến trúc ổ đĩa ảo (VFS) so với OneDrive Sync Client**:
  - `rClone Cloud Drive` hoạt động theo cơ chế **gắn ổ đĩa ảo từ đám mây (VFS)** — rất tối ưu để truy cập kho tài liệu lớn (SharePoint, kho lưu trữ) mà không ngốn dung lượng ổ cứng.
  - Tuy nhiên, ứng dụng **không hỗ trợ đồng sửa thời gian thực (co-authoring)** trong Word/Excel khi 2 người cùng mở đồng thời 1 file, và khi sửa 1 tệp lớn sẽ tải lại cả tệp (thay vì đồng bộ theo block nhỏ). Với các tệp Word/Excel cần nhiều người cùng sửa trực tiếp một lúc, nên mở trực tiếp trên trình duyệt hoặc dùng OneDrive Client cho riêng thư mục đó.
- **Kết nối & bảo mật**: Ứng dụng kết nối trực tiếp tới Microsoft Graph / OneDrive bằng tài khoản của chính bạn; mọi cấu hình & token được lưu cục bộ trên máy cá nhân (`%LOCALAPPDATA%\rclone-winmgr` trên Windows hoặc `~/.config/rclone-cloud-drive` trên Linux).
- **Quản lý dung lượng đệm cục bộ**: Tệp mở/chỉnh sửa gần đây được lưu đệm để mở nhanh hơn (mặc định tối đa `20 GB`, có thể điều chỉnh từ `5 GB` – `100 GB` trong **Cài đặt ⚙**).
- **Google Drive (giai đoạn thử nghiệm)**:
  - Người dùng cần nhập **OAuth Desktop Client ID & Client Secret** riêng từ Google Cloud Console (đã bật Google Drive API). Ứng dụng dùng trình duyệt hệ thống, PKCE S256 và cổng loopback cục bộ.
  - Khi một ổ Google Drive đã gắn cho phép ghi, các đích bổ sung cùng Drive (thư mục con / chồng phạm vi) sẽ được chuyển sang **chỉ đọc** để tránh xung đột ghi.
  - Để bảo toàn dữ liệu, thao tác **tạm dừng ổ** hoặc **ngắt tài khoản** sẽ bị từ chối khi còn tệp đang chờ tải, lỗi tải hoặc không xác minh được trạng thái live từ `--rc`. Đăng nhập lại tài khoản sẽ giữ nguyên hàng đợi thay vì dừng cưỡng bức ổ đang bận.
  - Nút tạo liên kết chia sẻ nhanh kiểu OneDrive trong Explorer hiện **tạm tắt** với Google Drive để tránh cấp quyền xem công khai ngoài ý muốn; hãy chia sẻ trực tiếp trên `drive.google.com`.
- **Tránh tắt nóng khi đang tải lên**: Nếu vừa lưu nhiều tệp lớn vào ổ đám mây, hãy nhìn trạng thái ở **Trang chủ / Hoạt động** hoặc chọn **Thoát ứng dụng** ở menu khay hệ thống để ứng dụng xả nốt hàng đợi tải lên trước khi tắt máy.

---

<details>
<summary><strong>Thông tin dự án nền tảng (Upstream Rclone CLI &amp; Licenses)</strong></summary>

Dự án này được phát triển trên nền mã nguồn mở [Rclone](https://rclone.org) (giấy phép MIT, xem tệp [COPYING](/COPYING)). Dưới đây là thông tin gốc của Rclone CLI:

<!-- markdownlint-disable-next-line first-line-heading no-inline-html -->
[<img src="https://rclone.org/img/logo_on_light__horizontal_color.svg" width="50%" alt="rclone logo">](https://rclone.org/#gh-light-mode-only)
<!-- markdownlint-disable-next-line no-inline-html -->
[<img src="https://rclone.org/img/logo_on_dark__horizontal_color.svg" width="50%" alt="rclone logo">](https://rclone.org/#gh-dark-mode-only)

[Website](https://rclone.org) |
[Documentation](https://rclone.org/docs/) |
[Download](https://rclone.org/downloads/) |
[Contributing](CONTRIBUTING.md) |
[Changelog](https://rclone.org/changelog/) |
[Installation](https://rclone.org/install/) |
[Forum](https://forum.rclone.org/)

[![Build Status](https://github.com/rclone/rclone/workflows/build/badge.svg)](https://github.com/rclone/rclone/actions?query=workflow%3Abuild)
[![Go Report Card](https://goreportcard.com/badge/github.com/rclone/rclone)](https://goreportcard.com/report/github.com/rclone/rclone)
[![GoDoc](https://godoc.org/github.com/rclone/rclone?status.svg)](https://godoc.org/github.com/rclone/rclone)
[![Docker Pulls](https://img.shields.io/docker/pulls/rclone/rclone)](https://hub.docker.com/r/rclone/rclone)

# Rclone

Rclone *("rsync for cloud storage")* is a command-line program to sync files and
directories to and from different cloud storage providers.

## Storage providers

- 1Fichier [:page_facing_up:](https://rclone.org/fichier/)
- Abrha Storage [:page_facing_up:](https://rclone.org/s3/#abrhastorage)
- Akamai Netstorage [:page_facing_up:](https://rclone.org/netstorage/)
- Alibaba Cloud (Aliyun) Object Storage System (OSS) [:page_facing_up:](https://rclone.org/s3/#alibaba-oss)
- Amazon S3 [:page_facing_up:](https://rclone.org/s3/)
- ArvanCloud Object Storage (AOS) [:page_facing_up:](https://rclone.org/s3/#arvan-cloud-object-storage-aos)
- Autonomys Auto Drive [:page_facing_up:](https://rclone.org/s3/#autonomys)
- Bizfly Cloud Simple Storage [:page_facing_up:](https://rclone.org/s3/#bizflycloud)
- Backblaze B2 [:page_facing_up:](https://rclone.org/b2/)
- Box [:page_facing_up:](https://rclone.org/box/)
- Ceph [:page_facing_up:](https://rclone.org/s3/#ceph)
- China Mobile Ecloud Elastic Object Storage (EOS) [:page_facing_up:](https://rclone.org/s3/#china-mobile-ecloud-eos)
- Citrix ShareFile [:page_facing_up:](https://rclone.org/sharefile/)
- Clever Cloud Cellar [:page_facing_up:](https://rclone.org/s3/#clever-cloud-cellar)
- Cloudflare R2 [:page_facing_up:](https://rclone.org/s3/#cloudflare-r2)
- Cloudinary [:page_facing_up:](https://rclone.org/cloudinary/)
- Cubbit DS3 [:page_facing_up:](https://rclone.org/s3/#Cubbit)
- DigitalOcean Spaces [:page_facing_up:](https://rclone.org/s3/#digitalocean-spaces)
- Digi Storage [:page_facing_up:](https://rclone.org/koofr/#digi-storage)
- dosya.dev [:page_facing_up:](https://rclone.org/dosya/)
- Dreamhost [:page_facing_up:](https://rclone.org/s3/#dreamhost)
- Drime [:page_facing_up:](https://rclone.org/s3/#drime)
- Dropbox [:page_facing_up:](https://rclone.org/dropbox/)
- Enterprise File Fabric [:page_facing_up:](https://rclone.org/filefabric/)
- Exaba [:page_facing_up:](https://rclone.org/s3/#exaba)
- Fastly Object Storage [:page_facing_up:](https://rclone.org/s3/#fastly)
- Fastmail Files [:page_facing_up:](https://rclone.org/webdav/#fastmail-files)
- FileLu [:page_facing_up:](https://rclone.org/filelu/)
- Filen [:page_facing_up:](https://rclone.org/filen/)
- Files.com [:page_facing_up:](https://rclone.org/filescom/)
- FlashBlade [:page_facing_up:](https://rclone.org/s3/#pure-storage-flashblade)
- FTP [:page_facing_up:](https://rclone.org/ftp/)
- GoFile [:page_facing_up:](https://rclone.org/gofile/)
- Google Cloud Storage [:page_facing_up:](https://rclone.org/googlecloudstorage/)
- Google Drive [:page_facing_up:](https://rclone.org/drive/)
- Google Photos [:page_facing_up:](https://rclone.org/googlephotos/)
- HDFS (Hadoop Distributed Filesystem) [:page_facing_up:](https://rclone.org/hdfs/)
- Hetzner Object Storage [:page_facing_up:](https://rclone.org/s3/#hetzner)
- Hetzner Storage Box [:page_facing_up:](https://rclone.org/sftp/#hetzner-storage-box)
- HiDrive [:page_facing_up:](https://rclone.org/hidrive/)
- Hippius [:page_facing_up:](https://rclone.org/s3/#hippius)
- Hitachi Content Platform (HCP) [:page_facing_up:](https://rclone.org/s3/#hcp)
- HTTP [:page_facing_up:](https://rclone.org/http/)
- Huawei Cloud Object Storage Service(OBS) [:page_facing_up:](https://rclone.org/s3/#huawei-obs)
- Huawei Drive [:page_facing_up:](https://rclone.org/huaweidrive/)
- iCloud Drive [:page_facing_up:](https://rclone.org/iclouddrive/)
- ImageKit [:page_facing_up:](https://rclone.org/imagekit/)
- Internet Archive [:page_facing_up:](https://rclone.org/internetarchive/)
- Internxt [:page_facing_up:](https://rclone.org/internxt/)
- Jottacloud [:page_facing_up:](https://rclone.org/jottacloud/)
- IBM COS S3 [:page_facing_up:](https://rclone.org/s3/#ibm-cos-s3)
- Impossible Cloud [:page_facing_up:](https://rclone.org/s3/#impossible-cloud)
- Infomaniak Swiss Backup (S3) [:page_facing_up:](https://rclone.org/s3/#infomaniak)
- Infomaniak Swiss Backup (Swift) [:page_facing_up:](https://rclone.org/swift/)
- Intercolo Object Storage [:page_facing_up:](https://rclone.org/s3/#intercolo)
- IONOS Cloud [:page_facing_up:](https://rclone.org/s3/#ionos)
- kDrive [:page_facing_up:](https://rclone.org/kdrive/)
- Koofr [:page_facing_up:](https://rclone.org/koofr/)
- Leviia Next [:page_facing_up:](https://rclone.org/webdav/#leviia-next-and-siimply)
- Leviia Object Storage [:page_facing_up:](https://rclone.org/s3/#leviia)
- Liara Object Storage [:page_facing_up:](https://rclone.org/s3/#liara-object-storage)
- Linkbox [:page_facing_up:](https://rclone.org/linkbox)
- Linode Object Storage [:page_facing_up:](https://rclone.org/s3/#linode)
- Magalu Object Storage [:page_facing_up:](https://rclone.org/s3/#magalu)
- Mail.ru Cloud [:page_facing_up:](https://rclone.org/mailru/)
- Memset Memstore [:page_facing_up:](https://rclone.org/swift/)
- MEGA [:page_facing_up:](https://rclone.org/mega/)
- MEGA S4 Object Storage [:page_facing_up:](https://rclone.org/s3/#mega)
- Memory [:page_facing_up:](https://rclone.org/memory/)
- Microsoft Azure Blob Storage [:page_facing_up:](https://rclone.org/azureblob/)
- Microsoft Azure Files Storage [:page_facing_up:](https://rclone.org/azurefiles/)
- Microsoft OneDrive [:page_facing_up:](https://rclone.org/onedrive/)
- Minio [:page_facing_up:](https://rclone.org/s3/#minio)
- Neon Object Storage [:page_facing_up:](https://rclone.org/s3/#neon)
- Nextcloud [:page_facing_up:](https://rclone.org/webdav/#nextcloud)
- Blomp Cloud Storage [:page_facing_up:](https://rclone.org/swift/)
- OpenDrive [:page_facing_up:](https://rclone.org/opendrive/)
- OpenStack Swift [:page_facing_up:](https://rclone.org/swift/)
- Oracle Cloud Storage [:page_facing_up:](https://rclone.org/swift/)
- Oracle Object Storage [:page_facing_up:](https://rclone.org/oracleobjectstorage/)
- Outscale [:page_facing_up:](https://rclone.org/s3/#outscale)
- OVHcloud Object Storage (Swift) [:page_facing_up:](https://rclone.org/swift/)
- OVHcloud Object Storage (S3-compatible) [:page_facing_up:](https://rclone.org/s3/#ovhcloud)
- ownCloud [:page_facing_up:](https://rclone.org/webdav/#owncloud)
- pCloud [:page_facing_up:](https://rclone.org/pcloud/)
- Petabox [:page_facing_up:](https://rclone.org/s3/#petabox)
- PikPak [:page_facing_up:](https://rclone.org/pikpak/)
- Pixeldrain [:page_facing_up:](https://rclone.org/pixeldrain/)
- premiumize.me [:page_facing_up:](https://rclone.org/premiumizeme/)
- put.io [:page_facing_up:](https://rclone.org/putio/)
- Proton Drive [:page_facing_up:](https://rclone.org/protondrive/)
- QingStor [:page_facing_up:](https://rclone.org/qingstor/)
- Qiniu Cloud Object Storage (Kodo) [:page_facing_up:](https://rclone.org/s3/#qiniu)
- Rabata Cloud Storage [:page_facing_up:](https://rclone.org/s3/#Rabata)
- Quatrix [:page_facing_up:](https://rclone.org/quatrix/)
- Rackspace Cloud Files [:page_facing_up:](https://rclone.org/swift/)
- RackCorp Object Storage [:page_facing_up:](https://rclone.org/s3/#RackCorp)
- RelAix.Storage [:page_facing_up:](https://rclone.org/s3/#relaix)
- rsync.net [:page_facing_up:](https://rclone.org/sftp/#rsync-net)
- Scaleway [:page_facing_up:](https://rclone.org/s3/#scaleway)
- Scality (RING / ARTESCA) [:page_facing_up:](https://rclone.org/s3/#scality)
- Seafile [:page_facing_up:](https://rclone.org/seafile/)
- Seagate Lyve Cloud [:page_facing_up:](https://rclone.org/s3/#lyve)
- SeaweedFS [:page_facing_up:](https://rclone.org/s3/#seaweedfs)
- Selectel Object Storage [:page_facing_up:](https://rclone.org/s3/#selectel)
- Servercore Object Storage [:page_facing_up:](https://rclone.org/s3/#servercore)
- SFTP [:page_facing_up:](https://rclone.org/sftp/)
- Shade [:page_facing_up:](https://rclone.org/shade/)
- Siimply by Leviia [:page_facing_up:](https://rclone.org/webdav/#leviia-next-and-siimply)
- SMB / CIFS [:page_facing_up:](https://rclone.org/smb/)
- Spectra Logic [:page_facing_up:](https://rclone.org/s3/#spectralogic)
- Storj [:page_facing_up:](https://rclone.org/storj/)
- SugarSync [:page_facing_up:](https://rclone.org/sugarsync/)
- Synology C2 Object Storage [:page_facing_up:](https://rclone.org/s3/#synology-c2)
- Tencent Cloud Object Storage (COS) [:page_facing_up:](https://rclone.org/s3/#tencent-cos)
- Uloz.to [:page_facing_up:](https://rclone.org/ulozto/)
- US3 Object Storage [:page_facing_up:](https://rclone.org/s3/#us3)
- Wasabi [:page_facing_up:](https://rclone.org/s3/#wasabi)
- WebDAV [:page_facing_up:](https://rclone.org/webdav/)
- Yandex Disk [:page_facing_up:](https://rclone.org/yandex/)
- Zadara Object Storage [:page_facing_up:](https://rclone.org/s3/#zadara)
- Zero Services (ZERO-Z3) [:page_facing_up:](https://rclone.org/s3/#zero-z3)
- Zoho WorkDrive [:page_facing_up:](https://rclone.org/zoho/)
- Zata.ai [:page_facing_up:](https://rclone.org/s3/#Zata)
- The local filesystem [:page_facing_up:](https://rclone.org/local/)

Please see [the full list of all storage providers and their features](https://rclone.org/overview/)

### Virtual storage providers

These backends adapt or modify other storage providers

- Alias: rename existing remotes [:page_facing_up:](https://rclone.org/alias/)
- Archive: read archive files [:page_facing_up:](https://rclone.org/archive/)
- Cache: cache remotes (DEPRECATED) [:page_facing_up:](https://rclone.org/cache/)
- Chunker: split large files [:page_facing_up:](https://rclone.org/chunker/)
- Combine: combine multiple remotes into a directory tree [:page_facing_up:](https://rclone.org/combine/)
- Compress: compress files [:page_facing_up:](https://rclone.org/compress/)
- Crypt: encrypt files [:page_facing_up:](https://rclone.org/crypt/)
- Hasher: hash files [:page_facing_up:](https://rclone.org/hasher/)
- Union: join multiple remotes to work together [:page_facing_up:](https://rclone.org/union/)

## Features

- MD5/SHA-1 hashes checked at all times for file integrity
- Timestamps preserved on files
- Partial syncs supported on a whole file basis
- [Copy](https://rclone.org/commands/rclone_copy/) mode to just copy new/changed
  files
- [Sync](https://rclone.org/commands/rclone_sync/) (one way) mode to make a directory
  identical
- [Bisync](https://rclone.org/bisync/) (two way) to keep two directories in sync
  bidirectionally
- [Check](https://rclone.org/commands/rclone_check/) mode to check for file hash
  equality
- Can sync to and from network, e.g. two different cloud accounts
- Optional large file chunking ([Chunker](https://rclone.org/chunker/))
- Optional transparent compression ([Compress](https://rclone.org/compress/))
- Optional encryption ([Crypt](https://rclone.org/crypt/))
- Optional FUSE mount ([rclone mount](https://rclone.org/commands/rclone_mount/))
- Multi-threaded downloads to local disk
- Can [serve](https://rclone.org/commands/rclone_serve/) local or remote files
  over HTTP/WebDAV/FTP/SFTP/DLNA

## Installation & documentation

Please see the [rclone website](https://rclone.org/) for:

- [Installation](https://rclone.org/install/)
- [Documentation & configuration](https://rclone.org/docs/)
- [Changelog](https://rclone.org/changelog/)
- [FAQ](https://rclone.org/faq/)
- [Storage providers](https://rclone.org/overview/)
- [Forum](https://forum.rclone.org/)
- ...and more

## Downloads

- <https://rclone.org/downloads/>

## License

This is free software under the terms of the MIT license (check the
[COPYING file](/COPYING) included in this package).

</details>
