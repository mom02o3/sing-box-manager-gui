#!/bin/sh
set -eu

fail() {
	printf '%s\n' "$*" >&2
	exit 1
}

fetch() {
	curl -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 15 --retry 2 "$@"
}

main() {
	[ "$#" -eq 0 ] || fail '用法：sh scripts/install.sh'
	[ -n "${HOME:-}" ] || fail '请先设置 HOME。'
	command -v curl >/dev/null 2>&1 || fail '安装需要 curl。'

	system=$(uname -s)
	case "$system" in
		Linux) os=linux ;;
		Darwin) os=darwin ;;
		*) fail "不支持的系统：$system" ;;
	esac
	machine=$(uname -m)
	case "$machine" in
		x86_64|amd64) arch=amd64 ;;
		aarch64|arm64) arch=arm64 ;;
		*) fail "不支持的架构：$machine" ;;
	esac
	if command -v sha256sum >/dev/null 2>&1; then
		set -- sha256sum
	elif command -v shasum >/dev/null 2>&1; then
		set -- shasum -a 256
	else
		fail '校验下载文件需要 sha256sum 或 shasum。'
	fi
	install_dir="$HOME/.local/bin"
	target="$install_dir/sbm"
	[ ! -d "$target" ] || fail "安装路径是目录：$target"

	releases=https://github.com/mom02o3/sing-box-manager-gui/releases
	tag_prefix="$releases/tag/"
	# 先解析正式版标签，让二进制和校验清单来自同一个发布。
	release_url=$(fetch --head -o /dev/null -w '%{url_effective}' "$releases/latest") || fail '无法查询最新正式版本。'
	case "$release_url" in
		"$tag_prefix"v?*) tag=${release_url#"$tag_prefix"} ;;
		*) fail '找不到本仓库的正式版本。' ;;
	esac
	case "$tag" in
		*[!a-zA-Z0-9._-]*) fail "无法识别发布标签：$tag" ;;
	esac

	asset="sbm-$os-$arch"
	mkdir -p "$install_dir"
	work_dir=$(mktemp -d "$install_dir/.sbm-install.XXXXXX")
	trap 'rm -rf "$work_dir"' 0
	trap 'exit 1' HUP INT TERM

	download_url="$releases/download/$tag"
	fetch -o "$work_dir/SHA256SUMS" "$download_url/SHA256SUMS" || fail '无法下载校验清单。'
	expected=$(awk -v asset="$asset" '$2 == asset || $2 == "*" asset { print $1 }' "$work_dir/SHA256SUMS")
	[ -n "$expected" ] || fail "校验清单中缺少 $asset。"
	fetch -o "$work_dir/$asset" "$download_url/$asset" || fail "无法下载 $asset。"
	actual=$("$@" < "$work_dir/$asset")
	[ "${actual%% *}" = "$expected" ] || fail "$asset 的 SHA256 校验失败。"

	chmod 0755 "$work_dir/$asset"
	mv -f "$work_dir/$asset" "$target"
	printf '已安装 sbm %s 到 %s\n' "$tag" "$target"
	case ":${PATH:-}:" in
		*":$install_dir:"*) printf '运行 sbm 启动管理器。\n' ;;
		*) printf '%s\n' '运行 ~/.local/bin/sbm 启动管理器，或先把 ~/.local/bin 加入 PATH。' ;;
	esac
}

main "$@"
