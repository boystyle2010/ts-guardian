# TS-Guardian

High-availability, fault-isolated Docker proxy with automated Tailscale (`tsnet`), Cloudflare Tunnel/Access sync, WhoIs SSO, and auto-sleep.

## Tính năng chính

* **Cô lập lỗi (Supervisor – Worker):** Mỗi container được phục vụ bởi 1 tiến trình `tsnet` độc lập, tự khởi động lại theo độ trễ tăng dần (Exponential Backoff) mà không làm sập các node khác.
* **Dự phòng nóng (Active – Passive HA):** Chạy song song 2 container cùng chia sẻ 1 state volume. Tự động chuyển đổi khi node chính tắt mềm (1–2 giây) hoặc sập đột ngột (~6 giây).
* **Auto-sleep & Wake-on-request:** Tự tắt container khi không có truy cập và tự đánh thức ngay khi có kết nối mới (hỗ trợ cả HTTP và TCP).
* **Tailscale WhoIs SSO:** Tự động chèn header `Remote-User`, `Remote-Email`, `Remote-Name` cho các ứng dụng hỗ trợ xác thực qua proxy.
* **Đồng bộ Cloudflare tự động:** Tự thêm/xóa Ingress Rule của Cloudflare Tunnel, bản ghi DNS `CNAME` (Proxied) và ứng dụng Cloudflare Access.
* **Web Dashboard nhúng sẵn:** Theo dõi trạng thái HA, danh sách node và thao tác Wake / Sleep / Restart Worker trực tiếp qua trình duyệt.

## Triển khai nhanh

```bash
cp .env.example .env
# Điền TS_AUTHKEY (và cấu hình Cloudflare nếu dùng) vào file .env
docker compose up -d
