#!/usr/bin/env bash
set -euo pipefail

IMAGE_TAG="${IMAGE_TAG:-ts-guardian:chaos-test}"
NET_NAME="tsg-chaos-net"
VOL_NAME="tsg-chaos-state"
PORT_1=18081
PORT_2=18082
INSTANCE="chaos"

log_step() { echo -e "\n============================================================"; echo "▶ $1"; echo "============================================================"; }
log_ok()   { echo "  [PASS] $1"; }
log_fail() { echo "  [FAIL] $1" >&2; exit 1; }

# Chờ điều kiện đúng với timeout (mặc định 15s)
wait_until() {
  local timeout="$1"
  local desc="$2"
  shift 2
  local end=$((SECONDS + timeout))
  while [ $SECONDS -lt $end ]; do
    if "$@" >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.5
  done
  log_fail "Hết thời gian chờ (${timeout}s): ${desc}"
}

get_role() {
  local port="$1"
  curl -sf "http://127.0.0.1:${port}/api/status" | jq -r '.role'
}

get_worker_count() {
  local port="$1"
  curl -sf "http://127.0.0.1:${port}/api/status" | jq -r '.workers | length'
}

# Trả về "<container_name> <port>" của node đang ACTIVE
get_active_node() {
  local r1 r2
  r1=$(get_role "$PORT_1" 2>/dev/null || echo "down")
  r2=$(get_role "$PORT_2" 2>/dev/null || echo "down")
  if [ "$r1" = "active" ] && [ "$r2" = "active" ]; then
    log_fail "PHÁT HIỆN SPLIT-BRAIN: Cả 2 node đều là ACTIVE!"
  fi
  if [ "$r1" = "active" ]; then
    echo "tsg-chaos-1 ${PORT_1}"
  elif [ "$r2" = "active" ]; then
    echo "tsg-chaos-2 ${PORT_2}"
  else
    return 1
  fi
}

cleanup() {
  local exit_code=$?
  if [ "$exit_code" -ne 0 ]; then
    echo -e "\n=== LOGS: tsg-chaos-1 ==="
    docker logs --tail 80 tsg-chaos-1 2>&1 || true
    echo -e "\n=== LOGS: tsg-chaos-2 ==="
    docker logs --tail 80 tsg-chaos-2 2>&1 || true
  fi
  echo -e "\n[Cleanup] Dọn dẹp môi trường chaos test..."
  docker rm -f tsg-chaos-1 tsg-chaos-2 app-normal app-sleeper app-other-shard app-discovered >/dev/null 2>&1 || true
  for i in $(seq 1 15); do
    docker rm -f "stress-app-${i}" >/dev/null 2>&1 || true
  done
  docker network rm "$NET_NAME" >/dev/null 2>&1 || true
  docker volume rm "$VOL_NAME" >/dev/null 2>&1 || true
}
trap cleanup EXIT

# ==============================================================================
# KHỞI TẠO MÔI TRƯỜNG
# ==============================================================================
cleanup
docker network create "$NET_NAME" >/dev/null
docker volume create "$VOL_NAME" >/dev/null

start_guardian() {
  local name="$1"
  local port="$2"
  docker run -d \
    --name "$name" \
    --network "$NET_NAME" \
    -p "127.0.0.1:${port}:8081" \
    -e "NODE_ID=${name}" \
    -e "INSTANCE_ID=${INSTANCE}" \
    -e "STATE_DIR=/data/state" \
    -e "TSG_MASTER_KEY=chaos-test-master-key-argon2id" \
    -e "HA_TTL=3s" \
    -e "HA_RENEW_INTERVAL=1s" \
    -e "DASHBOARD_ADDR=:8081" \
    -v /var/run/docker.sock:/var/run/docker.sock \
    -v "${VOL_NAME}:/data/state" \
    "$IMAGE_TAG" >/dev/null
}

# ==============================================================================
# LEVEL 1: KHỞI ĐỘNG, HEALTHCHECK & EMBEDDED DASHBOARD
# ==============================================================================
log_step "LEVEL 1: Khởi động cặp HA, kiểm tra /healthz và Embedded Dashboard"
start_guardian "tsg-chaos-1" "$PORT_1"
start_guardian "tsg-chaos-2" "$PORT_2"

wait_until 15 "tsg-chaos-1 mở Dashboard" curl -sf "http://127.0.0.1:${PORT_1}/api/status"
wait_until 15 "tsg-chaos-2 mở Dashboard" curl -sf "http://127.0.0.1:${PORT_2}/api/status"

H1=$(docker exec tsg-chaos-1 wget -qO- http://127.0.0.1:8080/healthz)
H2=$(docker exec tsg-chaos-2 wget -qO- http://127.0.0.1:8080/healthz)
[ "$H1" = "ok" ] && [ "$H2" = "ok" ] || log_fail "Healthcheck không trả về ok ($H1, $H2)"

curl -sf "http://127.0.0.1:${PORT_1}/" | grep -q "TS-Guardian Dashboard" || log_fail "Không tải được HTML Dashboard"
log_ok "Cả 2 node đều khỏe mạnh (/healthz=ok) và trả về giao diện Dashboard"

# ==============================================================================
# LEVEL 2: BẦU CHỌN HA & CHỐNG SPLIT-BRAIN
# ==============================================================================
log_step "LEVEL 2: Bầu chọn Active - Passive & Chống Split-Brain"
wait_until 10 "Có đúng 1 node lên ACTIVE" get_active_node
read -r ACTIVE_NODE ACTIVE_PORT <<< "$(get_active_node)"
if [ "$ACTIVE_NODE" = "tsg-chaos-1" ]; then
  PASSIVE_NODE="tsg-chaos-2"; PASSIVE_PORT="$PORT_2"
else
  PASSIVE_NODE="tsg-chaos-1"; PASSIVE_PORT="$PORT_1"
fi

[ "$(get_role "$PASSIVE_PORT")" = "passive" ] || log_fail "Node dự phòng không ở trạng thái passive"
docker exec "$ACTIVE_NODE" test -f "/data/state/.ha-lease-${INSTANCE}.json" || log_fail "Không thấy file lease trên shared volume"
log_ok "Active=${ACTIVE_NODE}, Passive=${PASSIVE_NODE}, file khóa HA hợp lệ"

# ==============================================================================
# LEVEL 3: DOCKER DISCOVERY & PHÂN CỤM SHARDING
# ==============================================================================
log_step "LEVEL 3: Phát hiện Container & Lọc Sharding theo INSTANCE_ID"
docker run -d --name app-normal --network "$NET_NAME" \
  -l "tsguardian.enable=true" \
  -l "tsguardian.name=app-normal" \
  -l "tsguardian.port=80" \
  -l "tsguardian.instance=${INSTANCE}" \
  alpine:3.21 sleep 3600 >/dev/null

docker run -d --name app-sleeper --network "$NET_NAME" \
  -l "tsguardian.enable=true" \
  -l "tsguardian.name=app-sleeper" \
  -l "tsguardian.port=80" \
  -l "tsguardian.instance=${INSTANCE}" \
  -l "tsguardian.auth.whois=true" \
  -l "tsguardian.sleep.timeout=10m" \
  alpine:3.21 sleep 3600 >/dev/null

docker run -d --name app-other-shard --network "$NET_NAME" \
  -l "tsguardian.enable=true" \
  -l "tsguardian.name=app-other-shard" \
  -l "tsguardian.port=80" \
  -l "tsguardian.instance=other-cluster" \
  alpine:3.21 sleep 3600 >/dev/null

wait_until 10 "Active nhận đủ 2 worker" bash -c "[ \$(curl -sf http://127.0.0.1:${ACTIVE_PORT}/api/status | jq '.workers | length') -eq 2 ]"
[ "$(get_worker_count "$PASSIVE_PORT")" -eq 0 ] || log_fail "Node Passive không được phép chạy worker!"
curl -sf "http://127.0.0.1:${ACTIVE_PORT}/api/status" | jq -e '.workers | map(.name) | index("app-other-shard") == null' >/dev/null \
  || log_fail "Lộ container từ shard khác!"
log_ok "Active nhận đúng 2/2 container của shard '${INSTANCE}', bỏ qua shard khác, Passive có 0 worker"

# ==============================================================================
# LEVEL 4: ĐIỀU KHIỂN SLEEP & WAKE THẬT QUA DASHBOARD API
# ==============================================================================
log_step "LEVEL 4: Điều khiển Sleep & Wake thật qua Dashboard API"
SLEEPER_ID=$(docker inspect -f '{{.Id}}' app-sleeper)

curl -sf -X POST "http://127.0.0.1:${ACTIVE_PORT}/api/action?action=sleep&id=${SLEEPER_ID}" >/dev/null
wait_until 10 "app-sleeper chuyển trạng thái Docker Running=false" bash -c "[ \"\$(docker inspect -f '{{.State.Running}}' app-sleeper)\" = 'false' ]"

IS_SLEEPING=$(curl -sf "http://127.0.0.1:${ACTIVE_PORT}/api/status" | jq -r ".workers[] | select(.name==\"app-sleeper\") | .sleeping")
[ "$IS_SLEEPING" = "true" ] || log_fail "Dashboard không báo app-sleeper đang ngủ (sleeping=${IS_SLEEPING})"
log_ok "Lệnh Sleep đã tắt container thật và giữ worker trực tuyến ở trạng thái sleeping=true"

curl -sf -X POST "http://127.0.0.1:${ACTIVE_PORT}/api/action?action=wake&id=${SLEEPER_ID}" >/dev/null
wait_until 10 "app-sleeper thức dậy Running=true" bash -c "[ \"\$(docker inspect -f '{{.State.Running}}' app-sleeper)\" = 'true' ]"

IS_SLEEPING=$(curl -sf "http://127.0.0.1:${ACTIVE_PORT}/api/status" | jq -r ".workers[] | select(.name==\"app-sleeper\") | .sleeping")
[ "$IS_SLEEPING" = "false" ] || log_fail "Dashboard không chuyển app-sleeper về sleeping=false"
log_ok "Lệnh Wake đã bật lại container thật và cập nhật trạng thái thức dậy"

# ==============================================================================
# LEVEL 5: VÒNG ĐỜI CONTAINER (STOP VS DESTROY)
# ==============================================================================
log_step "LEVEL 5: Kiểm chứng sự kiện Stop vs Destroy"
docker stop -t 1 app-normal >/dev/null
wait_until 10 "Worker app-normal bị gỡ khi stop" bash -c "[ \$(curl -sf http://127.0.0.1:${ACTIVE_PORT}/api/status | jq '.workers | length') -eq 1 ]"
log_ok "Container thường bị stop -> Worker tự động bị gỡ bỏ"

docker stop -t 1 app-sleeper >/dev/null
sleep 1
[ "$(get_worker_count "$ACTIVE_PORT")" -eq 1 ] || log_fail "Container có auto-sleep bị stop nhưng worker lại bị xóa mất!"
log_ok "Container có auto-sleep bị stop -> Worker vẫn được giữ sống"

docker rm -f app-sleeper >/dev/null
wait_until 10 "Worker app-sleeper bị gỡ khi destroy" bash -c "[ \$(curl -sf http://127.0.0.1:${ACTIVE_PORT}/api/status | jq '.workers | length') -eq 0 ]"
log_ok "Container bị xóa (destroy) -> Worker được dọn sạch"

# Bật lại app-normal cho các bài test tiếp theo
docker start app-normal >/dev/null
wait_until 10 "app-normal hoạt động trở lại" bash -c "[ \$(curl -sf http://127.0.0.1:${ACTIVE_PORT}/api/status | jq '.workers | length') -eq 1 ]"

# ==============================================================================
# LEVEL 6: CÔ LẬP LỖI (KILL WORKER CON BẰNG SIGKILL + RESTART)
# ==============================================================================
log_step "LEVEL 6: Cô lập lỗi — Giết tiến trình Worker con bên trong container Active"
NORMAL_ID=$(docker inspect -f '{{.Id}}' app-normal)
BEFORE_RESTARTS=$(curl -sf "http://127.0.0.1:${ACTIVE_PORT}/api/status" | jq -r ".workers[] | select(.name==\"app-normal\") | .restarts")

# Giết cưỡng bức toàn bộ tiến trình worker con (nếu đang chạy) + gửi lệnh restart
docker exec "$ACTIVE_NODE" sh -c 'pkill -9 -f "[m]ode=worker" || true' || true
curl -sf -X POST "http://127.0.0.1:${ACTIVE_PORT}/api/action?action=restart&id=${NORMAL_ID}" >/dev/null

sleep 1
[ "$(docker exec "$ACTIVE_NODE" wget -qO- http://127.0.0.1:8080/healthz)" = "ok" ] || log_fail "Supervisor bị chết theo Worker!"
AFTER_RESTARTS=$(curl -sf "http://127.0.0.1:${ACTIVE_PORT}/api/status" | jq -r ".workers[] | select(.name==\"app-normal\") | .restarts")
[ "$AFTER_RESTARTS" -gt "$BEFORE_RESTARTS" ] || log_fail "Bộ đếm restarts không tăng ($BEFORE_RESTARTS -> $AFTER_RESTARTS)"
log_ok "Supervisor vẫn sống khỏe mạnh sau khi giết Worker; restarts tăng (${BEFORE_RESTARTS} -> ${AFTER_RESTARTS})"

# ==============================================================================
# LEVEL 7: GRACEFUL FAILOVER (TẮT MỀM NODE ACTIVE)
# ==============================================================================
log_step "LEVEL 7: Graceful Failover — Tắt mềm ${ACTIVE_NODE}"
T_START=$SECONDS
docker stop "$ACTIVE_NODE" >/dev/null

wait_until 6 "${PASSIVE_NODE} chiếm quyền ACTIVE" bash -c "[ \"\$(curl -sf http://127.0.0.1:${PASSIVE_PORT}/api/status | jq -r '.role')\" = 'active' ]"
FAILOVER_TIME=$((SECONDS - T_START))
wait_until 10 "${PASSIVE_NODE} khôi phục worker app-normal" bash -c "[ \$(curl -sf http://127.0.0.1:${PASSIVE_PORT}/api/status | jq '.workers | length') -eq 1 ]"
log_ok "${PASSIVE_NODE} đã tiếp quản ACTIVE và khôi phục worker sau ~${FAILOVER_TIME}s"

# Bật lại node cũ -> phải đứng ở Passive
docker start "$ACTIVE_NODE" >/dev/null
wait_until 10 "${ACTIVE_NODE} khởi động lại" curl -sf "http://127.0.0.1:${ACTIVE_PORT}/api/status"
sleep 2
[ "$(get_role "$ACTIVE_PORT")" = "passive" ] || log_fail "${ACTIVE_NODE} bật lại nhưng lại tranh quyền ACTIVE!"
log_ok "${ACTIVE_NODE} bật lại đã tự ngoan ngoãn đứng ở chế độ PASSIVE"

# Hoán đổi biến Active/Passive
OLD_ACTIVE="$ACTIVE_NODE"; OLD_PORT="$ACTIVE_PORT"
ACTIVE_NODE="$PASSIVE_NODE"; ACTIVE_PORT="$PASSIVE_PORT"
PASSIVE_NODE="$OLD_ACTIVE"; PASSIVE_PORT="$OLD_PORT"

# ==============================================================================
# LEVEL 8: HARD CRASH FAILOVER (SIGKILL CƯỠNG BỨC)
# ==============================================================================
log_step "LEVEL 8: Hard Crash Failover — Giết nóng ${ACTIVE_NODE} bằng SIGKILL"
docker kill -s SIGKILL "$ACTIVE_NODE" >/dev/null

wait_until 10 "${PASSIVE_NODE} chiếm quyền sau khi hết HA_TTL" bash -c "[ \"\$(curl -sf http://127.0.0.1:${PASSIVE_PORT}/api/status | jq -r '.role')\" = 'active' ]"
wait_until 10 "${PASSIVE_NODE} khôi phục worker sau hard crash" bash -c "[ \$(curl -sf http://127.0.0.1:${PASSIVE_PORT}/api/status | jq '.workers | length') -eq 1 ]"
log_ok "${PASSIVE_NODE} đã phát hiện khóa chết và chiếm quyền ACTIVE thành công"

docker start "$ACTIVE_NODE" >/dev/null
wait_until 10 "${ACTIVE_NODE} hồi sinh ở chế độ PASSIVE" bash -c "[ \"\$(curl -sf http://127.0.0.1:${ACTIVE_PORT}/api/status | jq -r '.role')\" = 'passive' ]"
log_ok "${ACTIVE_NODE} hồi sinh an toàn ở chế độ PASSIVE"

OLD_ACTIVE="$ACTIVE_NODE"; OLD_PORT="$ACTIVE_PORT"
ACTIVE_NODE="$PASSIVE_NODE"; ACTIVE_PORT="$PASSIVE_PORT"
PASSIVE_NODE="$OLD_ACTIVE"; PASSIVE_PORT="$OLD_PORT"

# ==============================================================================
# LEVEL 9: PHÁ HOẠI FILE KHÓA (STALE MUTEX RECOVERY)
# ==============================================================================
log_step "LEVEL 9: Tự phục hồi khi bị kẹt file khóa rác (.ha-mutex-${INSTANCE}.lock)"
# Tạo file mutex rác có thời gian sửa đổi từ 10 giây trước
docker exec "$ACTIVE_NODE" sh -c "touch -t 202001010000 /data/state/.ha-mutex-${INSTANCE}.lock"
sleep 2
[ "$(get_role "$ACTIVE_PORT")" = "active" ] || log_fail "Node Active bị rớt quyền vì file mutex rác!"
[ "$(get_role "$PASSIVE_PORT")" = "passive" ] || log_fail "Phát sinh lỗi HA khi xử lý mutex rác!"
log_ok "Hệ thống tự dọn file mutex rác và giữ vững trạng thái HA"

# ==============================================================================
# LEVEL 10: STRESS TEST (THUNDERING HERD — 15 CONTAINER CÙNG LÚC)
# ==============================================================================
log_step "LEVEL 10: Stress Test — Bật và xóa dồn dập 15 container đồng loạt"
for i in $(seq 1 15); do
  docker run -d --name "stress-app-${i}" --network "$NET_NAME" \
    -l "tsguardian.enable=true" \
    -l "tsguardian.name=stress-app-${i}" \
    -l "tsguardian.port=80" \
    -l "tsguardian.instance=${INSTANCE}" \
    alpine:3.21 sleep 3600 >/dev/null &
done
wait

# Tổng kỳ vọng = 1 (app-normal) + 15 (stress-app) = 16
wait_until 20 "Active quản lý đủ 16 worker" bash -c "[ \$(curl -sf http://127.0.0.1:${ACTIVE_PORT}/api/status | jq '.workers | length') -eq 16 ]"
log_ok "Active đã bắt đủ 16/16 worker mà không bị race condition hay crash"

for i in $(seq 1 15); do
  docker rm -f "stress-app-${i}" >/dev/null &
done
wait

wait_until 20 "Active dọn sạch về còn đúng 1 worker" bash -c "[ \$(curl -sf http://127.0.0.1:${ACTIVE_PORT}/api/status | jq '.workers | length') -eq 1 ]"
log_ok "Đã dọn sạch 15 worker đồng loạt, không rò rỉ zombie worker"

# ==============================================================================
# LEVEL 11: AUTO-DISCOVERY, LƯU SETTINGS UI & MÔ PHỎNG MẤT ĐIỆN TOÀN HỆ THỐNG
# ==============================================================================
log_step "LEVEL 11: Auto-Discovery + Lưu Token qua UI + Mất điện đột ngột & Khởi động lại"

# 1. Tạo 1 container hoàn toàn KHÔNG có label tsguardian nào
docker run -d --name app-discovered --network "$NET_NAME" alpine:3.21 sleep 3600 >/dev/null

# 2. Kiểm tra API Auto-Discovery phát hiện được app-discovered
wait_until 10 "API /api/discover phát hiện app-discovered" bash -c \
  "curl -sf http://127.0.0.1:${ACTIVE_PORT}/api/discover | jq -e '.[] | select(.container_name==\"app-discovered\")' >/dev/null"
log_ok "Auto-Discovery đã tự phát hiện container không nhãn 'app-discovered'"

# 3. Lưu Token & Cài đặt trực tiếp qua UI API (không dùng .env)
curl -sf -X POST "http://127.0.0.1:${ACTIVE_PORT}/api/settings" \
  -H "Content-Type: application/json" \
  -d '{"ts_authkey":"dummy-ts-key-auth-chaos-persisted","cf_enabled":false}' >/dev/null

# 4. Thêm app-discovered qua Dashboard (chế độ đơn giản)
curl -sf -X POST "http://127.0.0.1:${ACTIVE_PORT}/api/containers" \
  -H "Content-Type: application/json" \
  -d '{"container_name":"app-discovered","name":"app-discovered","port":"80"}' >/dev/null

wait_until 10 "Active nhận đủ 2 worker (app-normal + app-discovered)" bash -c \
  "[ \$(curl -sf http://127.0.0.1:${ACTIVE_PORT}/api/status | jq '.workers | length') -eq 2 ]"
log_ok "Đã lưu Token và kích hoạt 'app-discovered' trực tiếp từ Dashboard API"

# 4.5. Xác minh config.json trên ổ đĩa đã mã hóa bằng Argon2id + AES-256-GCM (không lộ plaintext)
if docker exec "$ACTIVE_NODE" grep -q "dummy-ts-key-auth-chaos-persisted" /data/state/config.json; then
  log_fail "LỖI BẢO MẬT: config.json vẫn chứa TS_AUTHKEY dạng plaintext!"
fi
docker exec "$ACTIVE_NODE" grep -q "enc:v1:" /data/state/config.json \
  || log_fail "config.json không có chữ ký mã hóa enc:v1:"
log_ok "Token trong /data/state/config.json đã được mã hóa an toàn (enc:v1:, không lộ plaintext)"

# 5. MÔ PHỎNG MẤT ĐIỆN ĐỘT NGỘT: giết cưỡng bức TẤT CẢ container cùng lúc (không graceful shutdown)
docker kill -s SIGKILL tsg-chaos-1 tsg-chaos-2 app-normal app-discovered >/dev/null
sleep 1

# 6. MÔ PHỎNG CÓ ĐIỆN TRỞ LẠI: khởi động lại toàn bộ hệ thống
docker start app-normal app-discovered tsg-chaos-1 tsg-chaos-2 >/dev/null

wait_until 15 "tsg-chaos-1 hồi sinh sau mất điện" curl -sf "http://127.0.0.1:${PORT_1}/api/status"
wait_until 15 "tsg-chaos-2 hồi sinh sau mất điện" curl -sf "http://127.0.0.1:${PORT_2}/api/status"
wait_until 12 "Bầu chọn lại đúng 1 ACTIVE sau mất điện" get_active_node
read -r REBOOT_ACTIVE REBOOT_PORT <<< "$(get_active_node)"

# 7. Xác minh Token cài đặt vẫn còn nguyên sau mất điện
HAS_KEY=$(curl -sf "http://127.0.0.1:${REBOOT_PORT}/api/settings" | jq -r '.has_ts_authkey')
[ "$HAS_KEY" = "true" ] || log_fail "Mất TS_AUTHKEY trong config.json sau khi mất điện!"

# 8. Xác minh cả container dùng Label lẫn container thêm từ UI đều tự phục hồi với IP mới
wait_until 15 "Phục hồi đủ 2 worker sau mất điện" bash -c \
  "[ \$(curl -sf http://127.0.0.1:${REBOOT_PORT}/api/status | jq '.workers | length') -eq 2 ]"

curl -sf "http://127.0.0.1:${REBOOT_PORT}/api/status" | jq -e '
  (.workers | map(.name) | index("app-normal") != null) and
  (.workers | map(.name) | index("app-discovered") != null) and
  ([.workers[].target_ip] | all(. != ""))
' >/dev/null || log_fail "Worker sau khi mất điện phục hồi thiếu hoặc rỗng IP!"

log_ok "Sau mất điện & khởi động lại: HA ổn định (${REBOOT_ACTIVE}), Token còn nguyên, cả 2 container (Label + UI) tự khôi phục đúng IP!"

echo -e "\n🎉 TOÀN BỘ 11/11 KỊCH BẢN CHAOS TEST ĐÃ VƯỢT QUA THÀNH CÔNG!"
