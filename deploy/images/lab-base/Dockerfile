FROM ubuntu:22.04

ENV DEBIAN_FRONTEND=noninteractive

RUN printf '%s\n' \
    'deb http://mirrors.nju.edu.cn/ubuntu/ jammy main restricted universe multiverse' \
    'deb http://mirrors.nju.edu.cn/ubuntu/ jammy-updates main restricted universe multiverse' \
    'deb http://mirrors.nju.edu.cn/ubuntu/ jammy-backports main restricted universe multiverse' \
    'deb http://mirrors.nju.edu.cn/ubuntu/ jammy-security main restricted universe multiverse' \
    > /etc/apt/sources.list \
    && apt-get update \
    && apt-get install -y --no-install-recommends \
       openssh-server vim curl wget unzip net-tools iproute2 ca-certificates \
    && rm -rf /var/lib/apt/lists/*

# 每个容器首次启动时生成独立 host key；重启后保留。
RUN rm -f /etc/ssh/ssh_host_* \
    && printf '%s\n' \
       'PermitRootLogin yes' \
       'PasswordAuthentication yes' \
       'AllowTcpForwarding yes' \
       'GatewayPorts no' \
       > /etc/ssh/sshd_config.d/99-lab.conf

COPY entrypoint.sh /usr/local/bin/lab-entrypoint
RUN chmod 0755 /usr/local/bin/lab-entrypoint

EXPOSE 22
ENTRYPOINT ["/usr/local/bin/lab-entrypoint"]
