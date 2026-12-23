#!/bin/sh
# Run as the desktop user. The system service only uses the installed, root-owned copies.
set -eu
cd "$(dirname "$0")"
out=../../build/signal-guard
mkdir -p "$out"
cc -Wall -Wextra -Werror -O2 attach.c -lbpf -o "$out/attach"
for type in guard probe; do
    flag=
    if [ "$type" = probe ]; then flag=-DPROBE_ONLY; fi
    clang -Wall -Werror -O2 -g -target bpf -I/usr/include/"$(gcc -dumpmachine)" $flag -c guard.bpf.c -o "$out/$type.bpf.o"
done
