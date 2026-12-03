#!/bin/bash
# 采集真实命令输出作为解析器验收样本
out=/mnt/d/pojun/recon/testdata
mkdir -p "$out"
ip addr show > "$out/ip_addr.txt" 2>&1
ip route show > "$out/ip_route.txt" 2>&1
ip neigh show > "$out/ip_neigh.txt" 2>&1
cat /etc/hosts > "$out/hosts.txt" 2>&1
ss -an > "$out/ss_an.txt" 2>&1
for f in "$out"/*; do echo "=== $(basename $f) ($(wc -l < $f) lines) ==="; done
echo "--- ip route 样本 ---"
cat "$out/ip_route.txt"
