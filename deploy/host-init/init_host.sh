#!/usr/bin/env bash
# 初始化单台实验宿主机：隔离网桥、网关目录、iptables-legacy 与单实例 Nginx Stream 网关。
set -euo pipefail

CENTER_IP="${CENTER_IP:?需设置平台中心机内网 IP（Docker :2376 白名单）}"
DATA_SOURCE_IP="${DATA_SOURCE_IP:-192.168.0.216}"
MIRROR_IP="${MIRROR_IP:-210.28.130.3}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

if [[ ${EUID} -ne 0 ]]; then
  echo "必须以 root 运行" >&2
  exit 1
fi

# 1. 隔离网络：192.168.240.0/22，禁止容器间互通。
if docker network inspect lab_net >/dev/null 2>&1; then
  SUBNET="$(docker network inspect lab_net -f '{{range .IPAM.Config}}{{.Subnet}}{{end}}')"
  ICC="$(docker network inspect lab_net -f '{{index .Options "com.docker.network.bridge.enable_icc"}}')"
  if [[ "${SUBNET}" != "192.168.240.0/22" || "${ICC}" != "false" ]]; then
    echo "lab_net 已存在但参数不符合要求（subnet=${SUBNET}, enable_icc=${ICC}），请人工核对后删除重建" >&2
    exit 1
  fi
else
  docker network create lab_net \
    --subnet 192.168.240.0/22 --gateway 192.168.240.1 \
    -o com.docker.network.bridge.enable_icc=false
fi

# 2. 网关目录与初始版本 v0；已发布到 v1+ 的宿主机拒绝重跑，避免静默回退。
CURRENT_TARGET="$(readlink /data/gateway/current 2>/dev/null || true)"
if [[ -n "${CURRENT_TARGET}" && "${CURRENT_TARGET}" != "/etc/nginx/gateway/releases/v0" ]]; then
  echo "网关已指向 ${CURRENT_TARGET}，拒绝重跑初始化脚本以免回退版本" >&2
  exit 1
fi
mkdir -p /data/lab_groups /data/public_pkgs /data/gateway/releases/v0
chmod 700 /data/lab_groups
: > /data/gateway/releases/v0/stream.conf
cat > /data/gateway/releases/v0/version.conf <<'CONF'
server {
    listen 127.0.0.1:18080;
    location = /version {
        default_type text/plain;
        return 200 "v0";
    }
}
CONF
install -m 0644 "${SCRIPT_DIR}/base_nginx.conf" /data/gateway/base_nginx.conf
if [[ -d /data/gateway/current && ! -L /data/gateway/current ]]; then
  echo "/data/gateway/current 是普通目录，请人工确认后删除再重试" >&2
  exit 1
fi
ln -sfn /etc/nginx/gateway/releases/v0 /data/gateway/current

# 3. 单实例网关容器（host 网络，配置目录可写，主配置只读）。
docker rm -f lab-stream-gateway >/dev/null 2>&1 || true
docker run -d --pull=never --name lab-stream-gateway --network=host --restart=unless-stopped \
  -v /data/gateway:/etc/nginx/gateway \
  -v /data/gateway/base_nginx.conf:/etc/nginx/nginx.conf:ro \
  nginx:1.27-alpine

for i in $(seq 1 20); do
  if [[ "$(docker exec lab-stream-gateway wget -qO- http://127.0.0.1:18080/version 2>/dev/null)" == "v0" ]]; then
    break
  fi
  if [[ ${i} -eq 20 ]]; then
    echo "网关容器未在 10s 内就绪，请检查 docker logs lab-stream-gateway" >&2
    exit 1
  fi
  sleep 0.5
done

# 4. iptables-legacy 规则 + systemd 持久化。
cat > /usr/local/sbin/lab-firewall-apply.sh <<'FIREWALL'
#!/usr/bin/env bash
set -euo pipefail
CENTER_IP="${CENTER_IP:?}"
DATA_SOURCE_IP="${DATA_SOURCE_IP:-192.168.0.216}"
MIRROR_IP="${MIRROR_IP:-210.28.130.3}"
NET="192.168.240.0/22"
IPT="$(command -v iptables-legacy || command -v iptables || true)"
: "${IPT:?iptables 未安装}"

"${IPT}" -F LAB-FIREWALL 2>/dev/null || "${IPT}" -N LAB-FIREWALL
"${IPT}" -A LAB-FIREWALL -i lo -j ACCEPT
"${IPT}" -A LAB-FIREWALL -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
"${IPT}" -A LAB-FIREWALL -p tcp --dport 2376 -s "${CENTER_IP}" -j ACCEPT
"${IPT}" -A LAB-FIREWALL -p tcp --dport 2376 -j DROP
"${IPT}" -A LAB-FIREWALL -s "${NET}" -p tcp --dport 22 -j DROP
"${IPT}" -A LAB-FIREWALL -s "${NET}" -p tcp --dport 20020:25019 -j DROP
"${IPT}" -A LAB-FIREWALL -j RETURN
"${IPT}" -C INPUT -j LAB-FIREWALL 2>/dev/null || "${IPT}" -I INPUT 1 -j LAB-FIREWALL

"${IPT}" -F LAB-DOCKER-USER 2>/dev/null || "${IPT}" -N LAB-DOCKER-USER
"${IPT}" -A LAB-DOCKER-USER -m conntrack --ctstate ESTABLISHED,RELATED -j RETURN
"${IPT}" -A LAB-DOCKER-USER -s "${NET}" -d "${DATA_SOURCE_IP}" -j RETURN
"${IPT}" -A LAB-DOCKER-USER -s "${NET}" -d "${MIRROR_IP}" -j RETURN
"${IPT}" -A LAB-DOCKER-USER -s "${NET}" -p tcp --dport 22 -j DROP
"${IPT}" -A LAB-DOCKER-USER -s "${NET}" -p tcp --dport 2376 -j DROP
"${IPT}" -A LAB-DOCKER-USER -s "${NET}" -p tcp --dport 20020:25019 -j DROP
"${IPT}" -A LAB-DOCKER-USER -j RETURN
"${IPT}" -C DOCKER-USER -j LAB-DOCKER-USER 2>/dev/null || "${IPT}" -I DOCKER-USER 1 -j LAB-DOCKER-USER
FIREWALL
chmod 0755 /usr/local/sbin/lab-firewall-apply.sh

cat > /etc/systemd/system/lab-firewall.service <<UNIT
[Unit]
Description=Lab host firewall (iptables-legacy)
After=docker.service
Requires=docker.service

[Service]
Type=oneshot
Environment=CENTER_IP=${CENTER_IP}
Environment=DATA_SOURCE_IP=${DATA_SOURCE_IP}
Environment=MIRROR_IP=${MIRROR_IP}
ExecStart=/usr/local/sbin/lab-firewall-apply.sh
RemainAfterExit=yes

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl enable lab-firewall.service
systemctl restart lab-firewall.service

echo "宿主机初始化完成：lab_net / data 目录 / 网关容器 / lab-firewall.service"
