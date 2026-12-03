#!/bin/sh
set -eu

mkdir -p /run/sshd /var/lib/lab-init
# 只补全缺失的主机密钥，容器重启后指纹保持不变。
ssh-keygen -A

exec /usr/sbin/sshd -D -e
