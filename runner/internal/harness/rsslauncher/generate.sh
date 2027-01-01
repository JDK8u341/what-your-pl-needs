#!/bin/sh
# Reproducible Linux launch images, generated with Zig 0.15.2's Clang/LLD.
set -eu
cd "$(dirname "$0")"
ZIG="${ZIG:-zig}"
for pair in x86_64:amd64 aarch64:arm64; do
  target=${pair%:*}
  arch=${pair#*:}
  "$ZIG" cc -target "$target-linux-musl" -Os -ffreestanding -fno-builtin \
    -fno-stack-protector -fno-unwind-tables -fno-asynchronous-unwind-tables \
    -fno-pic -nostdlib -static -Wl,-e,_start,--build-id=none -s \
    launcher.c -o "launcher-$arch.elf"
done
sha256sum launcher-amd64.elf launcher-arm64.elf
