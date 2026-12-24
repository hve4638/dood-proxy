#!/usr/bin/env bash
# Run after packaging. Never install to the system during a test.
set -euo pipefail
(( EUID != 0 )) || { echo "Run as a regular user" >&2; exit 1; }
tmp=$(mktemp -d)
trap 'rm -r -- "${tmp:?}"' EXIT
export HOME="${tmp:?}" XDG_CONFIG_HOME="${tmp:?}/config"
export assets="${tmp:?}/assets"
mkdir "${assets:?}"
cp dood-linux-amd64.tar.gz{,.sha256} "${assets:?}/"

# Use the release assets from this build for both install and update.
curl() {
  local url=${!#}
  local file=${url##*/}
  cp "${assets:?}/${file:?}" "${file:?}"
}
export -f curl
bash <install.sh
bin="${HOME:?}/.local/bin/dood"
cfg="${XDG_CONFIG_HOME:?}/dood/config.yaml"
grep -Fq 'roles: []' "${cfg:?}"
echo '# local setting' >>"${cfg:?}"
"${bin:?}" update
grep -Fq '# local setting' "${cfg:?}"
cmp dood "${bin:?}"

echo invalid > "${assets:?}/dood-linux-amd64.tar.gz.sha256"
if "${bin:?}" update; then
  echo "Accepted an invalid checksum" >&2
  exit 1
fi
cmp dood "${bin:?}"
