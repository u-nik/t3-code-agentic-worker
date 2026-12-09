#!/usr/bin/env bash
# Sign and notarize a macOS binary with Apple's own tools.
#
# GoReleaser calls this as a post-build hook for darwin targets, so the
# archives contain the signed binaries. It does nothing unless
# MACOS_SIGN_IDENTITY is set (local and CI snapshot builds stay unsigned).
#
#   MACOS_SIGN_IDENTITY     codesign identity (name or SHA-1 of a
#                           "Developer ID Application" certificate)
#   MACOS_SIGN_KEYCHAIN     optional keychain that holds the identity
#   MACOS_NOTARY_KEY_PATH   App Store Connect API key (.p8); notarization is
#   MACOS_NOTARY_KEY_ID     skipped when MACOS_NOTARY_KEY_PATH is unset
#   MACOS_NOTARY_ISSUER_ID
#   MACOS_NOTARY_TIMEOUT    how long to wait for Apple (default 30m)
set -euo pipefail

bin="${1:?usage: macos-sign.sh <binary>}"

if [[ -z "${MACOS_SIGN_IDENTITY:-}" ]]; then
  echo "macos-sign: MACOS_SIGN_IDENTITY is not set, leaving $bin unsigned"
  exit 0
fi
if [[ "$(uname -s)" != "Darwin" ]]; then
  echo "macos-sign: signing needs macOS (codesign, notarytool)" >&2
  exit 1
fi

keychain_args=()
if [[ -n "${MACOS_SIGN_KEYCHAIN:-}" ]]; then
  keychain_args=(--keychain "$MACOS_SIGN_KEYCHAIN")
fi

codesign --force --timestamp --options runtime --identifier t3aw \
  --sign "$MACOS_SIGN_IDENTITY" "${keychain_args[@]+"${keychain_args[@]}"}" "$bin"
codesign --verify --strict --verbose=2 "$bin"

if [[ -z "${MACOS_NOTARY_KEY_PATH:-}" ]]; then
  echo "macos-sign: MACOS_NOTARY_KEY_PATH is not set, skipping notarization"
  exit 0
fi

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
zip="$work/t3aw.zip"
# notarytool accepts zip, pkg and dmg; a bare binary goes in a zip.
ditto -c -k --keepParent "$bin" "$zip"

notary=(--key "$MACOS_NOTARY_KEY_PATH" --key-id "${MACOS_NOTARY_KEY_ID:?}" --issuer "${MACOS_NOTARY_ISSUER_ID:?}")
if ! xcrun notarytool submit "$zip" "${notary[@]}" --wait --timeout "${MACOS_NOTARY_TIMEOUT:-30m}" \
  --output-format json >"$work/result.json"; then
  cat "$work/result.json" >&2 || true
  echo "macos-sign: notarization of $bin failed or timed out; a timed-out" \
    "submission keeps running at Apple (xcrun notarytool history)" >&2
  exit 1
fi

status="$(/usr/bin/plutil -extract status raw -o - "$work/result.json")"
id="$(/usr/bin/plutil -extract id raw -o - "$work/result.json")"
echo "macos-sign: notarization $id: $status ($bin)"
if [[ "$status" != "Accepted" ]]; then
  xcrun notarytool log "$id" "${notary[@]}" || true
  exit 1
fi
