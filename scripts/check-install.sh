#!/bin/sh
# check-install.sh checks the install and uninstall paths: the systemd unit,
# the example env file, the tree that make install writes, the reinstall and
# uninstall rules, and (when available) systemd-analyze verify on a copy of
# the unit. Run it with `make check-install` from the repository root.
#
# REQUIRE_SYSTEMD=1 makes a missing systemd-analyze a failure. CI sets it.
set -eu

REPO=$(cd "$(dirname "$0")/.." && pwd)
UNIT="$REPO/deploy/systemd/astral-sentineld.service"
ENV_EXAMPLE="$REPO/deploy/env/astral-sentinel.env.example"
TMP_ROOT=$(mktemp -d)
trap 'rm -rf "$TMP_ROOT"' EXIT
trap 'exit 1' INT TERM
failures=0

fail() {
	echo "FAIL: $*" >&2
	failures=$((failures + 1))
}

# file_mode prints the octal permission bits of a file on GNU and BSD stat.
file_mode() {
	stat -c '%a' "$1" 2>/dev/null || stat -f '%Lp' "$1"
}

expect_file() {
	[ -f "$1" ] || fail "missing file: $1"
}

expect_absent() {
	[ ! -e "$1" ] || fail "should be absent: $1"
}

expect_mode() {
	got=$(file_mode "$1")
	[ "$got" = "$2" ] || fail "mode of $1 is $got, want $2"
}

expect_same() {
	cmp -s "$1" "$2" || fail "$1 differs from $2"
}

# make_target runs a Makefile target with DESTDIR set to the given directory.
# Extra arguments are passed to make as-is.
make_target() {
	dest=$1
	target=$2
	shift 2
	make -s -C "$REPO" "$target" DESTDIR="$dest" "$@"
}

# check_setup_values fails when a file holds a URL, an IPv4 address or an
# IPv6 address (Rule 9: no setup-specific values in shipped files).
check_setup_values() {
	if grep -Eq '://' "$1"; then fail "$1 contains a URL"; fi
	if grep -Eq '[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+' "$1"; then fail "$1 contains an IPv4 address"; fi
	if grep -Eq '([0-9a-fA-F]{1,4}:){2,}' "$1"; then fail "$1 contains an IPv6 address"; fi
}

check_unit_directives() {
	for line in \
		'Description=Astral Sentinel daemon (12V-2x6 connector watchdog)' \
		'After=network-online.target' \
		'Wants=network-online.target' \
		'StartLimitIntervalSec=0' \
		'User=root' \
		'Group=root' \
		'Type=notify' \
		'WatchdogSec=30' \
		'Restart=always' \
		'RestartSec=5' \
		'EnvironmentFile=/etc/astral-sentinel/env' \
		'ExecStartPre=/usr/local/bin/astral-sentineld check /etc/astral-sentinel/astral-sentinel.yaml' \
		'ExecStart=/usr/local/bin/astral-sentineld run --config /etc/astral-sentinel/astral-sentinel.yaml' \
		'NoNewPrivileges=yes' \
		'PrivateTmp=yes' \
		'ProtectHome=yes' \
		'ProtectKernelModules=yes' \
		'ProtectKernelLogs=yes' \
		'WantedBy=multi-user.target'
	do
		# A later assignment overrides an earlier one, so each key must appear once.
		key=${line%%=*}
		count=$(grep -c "^$key=" "$UNIT" || true)
		[ "$count" = 1 ] || fail "unit sets $key $count times, want once"
		grep -qxF "$line" "$UNIT" || fail "unit lacks: $line"
	done
}

check_unit_forbidden_directives() {
	for key in ProtectSystem ProtectControlGroups ProtectKernelTunables \
		PrivateDevices DevicePolicy MemoryDenyWriteExecute \
		SystemCallFilter CapabilityBoundingSet
	do
		if grep -q "^$key=" "$UNIT"; then fail "unit must not set $key"; fi
	done
}

check_unit() {
	check_unit_directives
	check_unit_forbidden_directives
	check_setup_values "$UNIT"
}

check_env_example() {
	bad=$(grep -vE '^(#|$)' "$ENV_EXAMPLE" | grep -vE '^[A-Z_][A-Z0-9_]*=$' || true)
	[ -z "$bad" ] || fail "env example has lines that are not NAME=: $bad"

	names=$(grep -Eho '[a-z_]+_env: *[A-Za-z_][A-Za-z0-9_]*' "$REPO"/examples/*.yaml |
		sed 's/.*: *//' | sort -u)
	[ -n "$names" ] || fail "no *_env keys found in examples/*.yaml"
	for name in $names; do
		grep -qxF "$name=" "$ENV_EXAMPLE" || fail "env example lacks $name, used by examples/*.yaml"
	done

	check_setup_values "$ENV_EXAMPLE"
}

check_install_tree() {
	dest="$TMP_ROOT/tree"
	make_target "$dest" install

	for bin in astral-sentineld astral-sentinelctl; do
		expect_file "$dest/usr/local/bin/$bin"
		expect_mode "$dest/usr/local/bin/$bin" 755
	done

	unit_dst="$dest/etc/systemd/system/astral-sentineld.service"
	expect_file "$unit_dst"
	expect_mode "$unit_dst" 644
	expect_same "$unit_dst" "$UNIT"

	conf="$dest/etc/astral-sentinel/astral-sentinel.yaml"
	expect_file "$conf"
	expect_mode "$conf" 644
	expect_same "$conf" "$REPO/examples/astral-sentinel.yaml"

	env_example="$dest/etc/astral-sentinel/env.example"
	expect_file "$env_example"
	expect_mode "$env_example" 644
	expect_same "$env_example" "$ENV_EXAMPLE"

	env="$dest/etc/astral-sentinel/env"
	expect_file "$env"
	expect_mode "$env" 600
	expect_same "$env" "$ENV_EXAMPLE"
}

check_reinstall_keeps_edits() {
	dest="$TMP_ROOT/reinstall"
	make_target "$dest" install

	conf="$dest/etc/astral-sentinel/astral-sentinel.yaml"
	env="$dest/etc/astral-sentinel/env"
	env_example="$dest/etc/astral-sentinel/env.example"
	printf '# operator edit\n' >> "$conf"
	printf 'TG_TOKEN=operator-value\n' > "$env"
	cp "$conf" "$TMP_ROOT/conf.edited"
	cp "$env" "$TMP_ROOT/env.edited"
	printf 'stale example\n' > "$env_example"

	make_target "$dest" install

	expect_same "$conf" "$TMP_ROOT/conf.edited"
	expect_same "$env" "$TMP_ROOT/env.edited"
	expect_same "$env_example" "$ENV_EXAMPLE"
}

check_uninstall_keeps_config() {
	dest="$TMP_ROOT/uninstall"
	make_target "$dest" install
	make_target "$dest" uninstall

	expect_absent "$dest/usr/local/bin/astral-sentineld"
	expect_absent "$dest/usr/local/bin/astral-sentinelctl"
	expect_absent "$dest/etc/systemd/system/astral-sentineld.service"
	expect_file "$dest/etc/astral-sentinel/astral-sentinel.yaml"
	expect_file "$dest/etc/astral-sentinel/env"
}

check_uninstall_purge() {
	# The path has a space, so every path in the Makefile must be quoted.
	dest="$TMP_ROOT/purge stage"
	make_target "$dest" install
	make_target "$dest" uninstall PURGE=1

	expect_absent "$dest/usr/local/bin/astral-sentineld"
	expect_absent "$dest/etc/systemd/system/astral-sentineld.service"
	expect_absent "$dest/etc/astral-sentinel"
}

check_systemd_verify() {
	if ! command -v systemd-analyze >/dev/null 2>&1; then
		if [ "${REQUIRE_SYSTEMD:-0}" = 1 ]; then
			fail "systemd-analyze is missing and REQUIRE_SYSTEMD=1"
		else
			echo "skip: systemd-analyze not found (set REQUIRE_SYSTEMD=1 to make it required)"
		fi
		return 0
	fi

	dest="$TMP_ROOT/verify"
	make_target "$dest" install

	# Point ExecStart and ExecStartPre at the binary under DESTDIR.
	copy_dir="$TMP_ROOT/verify-unit"
	mkdir -p "$copy_dir"
	sed "s|/usr/local/bin/astral-sentineld|$dest/usr/local/bin/astral-sentineld|g" \
		"$dest/etc/systemd/system/astral-sentineld.service" \
		> "$copy_dir/astral-sentineld.service"

	systemd-analyze verify "$copy_dir/astral-sentineld.service" ||
		fail "systemd-analyze verify failed on the installed unit"
}

main() {
	check_unit
	check_env_example
	check_install_tree
	check_reinstall_keeps_edits
	check_uninstall_keeps_config
	check_uninstall_purge
	check_systemd_verify

	if [ "$failures" -ne 0 ]; then
		echo "check-install: $failures check(s) failed" >&2
		exit 1
	fi
	echo "check-install: all checks passed"
}

main "$@"
