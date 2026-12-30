#!/bin/bash
# Rewrites the lock of the GHIC contract. TestApproved then fails until the owner approves the new digest and
# APPROVED holds it. An agent changes APPROVED only on the owner's word.
set -euo pipefail
export LC_ALL=C
cd -- "$(dirname -- "$0")/v1alpha1"
find . -type f ! -name 'SHA256SUMS*' | sed 's|^\./||' | sort | while read -r f; do
  printf '%s  %s\n' "$(openssl dgst -sha256 -r "$f" | cut -d' ' -f1)" "$f"
done >SHA256SUMS.new
mv SHA256SUMS.new SHA256SUMS
echo "contract digest: $(openssl dgst -sha256 -r SHA256SUMS | cut -d' ' -f1)"
