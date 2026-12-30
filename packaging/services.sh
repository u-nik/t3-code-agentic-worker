#!/bin/sh
# postinst and prerm of the Debian package: restart the running t3aw services
# of all users after an upgrade, stop them before the package is removed.
case "$1:$2" in
configure:?*) action=try-restart ;;
remove:*) action=stop ;;
*) exit 0 ;;
esac
command -v systemctl >/dev/null || exit 0
for dir in /run/user/*/systemd; do
  [ -d "$dir" ] || continue
  uid="${dir#/run/user/}"
  uid="${uid%/systemd}"
  systemctl --user --machine="$uid@.host" daemon-reload || true
  systemctl --user --machine="$uid@.host" "$action" 't3aw@*.service' || true
done
