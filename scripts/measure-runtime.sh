#!/usr/bin/env bash
set -euo pipefail
PID="${1:-}"
if [[ -z "$PID" ]]; then
  PID="$(pgrep -n -x gomirror || true)"
fi
if [[ -z "$PID" || ! -r "/proc/$PID/stat" ]]; then
  echo "用法：$0 <gomirror PID>（或让 gomirror 进程名为 gomirror）" >&2
  exit 2
fi
CLK_TCK="$(getconf CLK_TCK 2>/dev/null || echo 100)"
NCPU="$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 1)"
read_cpu() { awk '{print $14+$15}' "/proc/$PID/stat"; }
A="$(read_cpu)"
T1="$(date +%s%N)"
sleep 1
B="$(read_cpu)"
T2="$(date +%s%N)"
ELAPSED="$(awk -v a="$T1" -v b="$T2" 'BEGIN{printf "%.3f",(b-a)/1000000000}')"
CPU="$(awk -v a="$A" -v b="$B" -v hz="$CLK_TCK" -v sec="$ELAPSED" 'BEGIN{if(sec>0)printf "%.2f",(b-a)/hz/sec*100;else print "0"}')"
printf 'gomirror PID: %s\n' "$PID"
ps -p "$PID" -o pid=,etime=,rss=,vsz=,comm= | awk '{printf "PID=%s elapsed=%s RSS=%.1fMiB VSZ=%.1fMiB command=%s\n",$1,$2,$3/1024,$4/1024,$5}'
printf 'CPU (1 core = 100%%): %s%% over %ss; host logical CPUs=%s\n' "$CPU" "$ELAPSED" "$NCPU"
if [[ -r "/proc/$PID/smaps_rollup" ]]; then
  awk '/^(Rss|Pss|Private_Clean|Private_Dirty):/ {printf "%s %.1fMiB\n",$1,$2/1024}' "/proc/$PID/smaps_rollup"
fi
