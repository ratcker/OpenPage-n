#!/usr/bin/env bash
set -euo pipefail

# При обновлении инструмента меняем вместе URL и SHA-256 архива для Linux amd64.
case "$1" in
  helm)
    url=https://get.helm.sh/helm-v4.3.0-linux-amd64.tar.gz
    sha=86584a54def73570558f66f5111cc53dfed56689637ae32c1201205d494f54fb
    file=linux-amd64/helm ;;
  actionlint)
    url=https://github.com/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_linux_amd64.tar.gz
    sha=8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8
    file=actionlint ;;
  syft)
    url=https://github.com/anchore/syft/releases/download/v1.58.0/syft_1.58.0_linux_amd64.tar.gz
    sha=8bf6b1b9f1cd0b9eaca595f8f4b45f5d2815850a5b0f78d31fac0023772d24e8
    file=syft ;;
  *) exit 2 ;;
esac
dir=$(mktemp -d)
curl --proto '=https' -fsSL --retry 3 --max-time 120 "$url" -o "$dir/tool.tgz"
echo "$sha  $dir/tool.tgz" | sha256sum --check
tar -xzf "$dir/tool.tgz" -C "$dir" "$file"
# GitHub Actions добавит этот каталог в PATH со следующего шага задания.
echo "$dir/$(dirname "$file")" >> "$GITHUB_PATH"
