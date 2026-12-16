#!/bin/sh
set -eu

SCRIPT_DIR=$(CDPATH= cd "$(dirname "$0")" && pwd)
PACKAGE_DIR=$(CDPATH= cd "$SCRIPT_DIR/.." && pwd)
PURGE=0

. "$SCRIPT_DIR/installer-common.sh"

usage() {
	printf '%s\n' "usage: sh scripts/uninstall.sh [--purge]"
}

while [ "$#" -gt 0 ]; do
	case "$1" in
		--purge)
			PURGE=1
			;;
		-h|--help)
			usage
			exit 0
			;;
		*)
			die "unknown argument: $1"
			;;
	esac
	shift
done

remove_shim_if_installed() {
	bin_path=$(stage_path "$BIN_DIR/$BINARY_NAME")
	if [ ! -x "$bin_path" ]; then
		return 0
	fi
	if [ -f "$(stage_path "$SYSTEMD_DIR/x-ui.service.d/xui-factor-shim.conf")" ]; then
		"$bin_path" shim disable >/dev/null 2>&1 || true
		info "disabled Xray shim"
	fi
}

main() {
	require_root
	require_linux
	remove_shim_if_installed
	disable_and_stop_service
	remove_systemd_service
	remove_command_link
	remove_installed_binary
	remove_shared_files
	if [ "$PURGE" -eq 1 ]; then
		assert_safe_purge_paths
		rm -rf "$(stage_path "$CONFIG_DIR")" "$(stage_path "$SHARE_DIR")"
		info "removed $CONFIG_DIR and $SHARE_DIR"
	else
		info "preserved config at $CONFIG_DIR"
	fi
	info "preserved backups at $BACKUP_DIR"
	info "did not modify /etc/x-ui/x-ui.db"
}

main
