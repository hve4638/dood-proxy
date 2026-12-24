#!/usr/bin/env bash
# Also embedded in dood for "dood update".
set -euo pipefail

install_dood() {
  if [[ $(uname -s) != Linux || $(uname -m) != x86_64 ]]; then
    echo "dood releases require Linux x86-64" >&2
    return 1
  fi
  local target config runtime engine
  if [[ $0 == dood-update ]]; then
    target=${1:?}
  elif (( EUID == 0 )); then
    target=/usr/local/bin/dood
    config=/etc/dood
    runtime=/run/dood
    engine=/run/docker.sock
  else
    target="${HOME:?}/.local/bin/dood"
    config="${HOME:?}/.config/dood"
    if [[ -v XDG_CONFIG_HOME ]]; then config="${XDG_CONFIG_HOME:?}/dood"; fi
    runtime="/run/user/${EUID:?}/dood"
    engine="/run/user/${EUID:?}/docker.sock"
    if [[ ! -S ${engine:?} && -S /run/docker.sock && -w /run/docker.sock ]]; then
      engine=/run/docker.sock
    fi
  fi

  local url=https://github.com/hve4638/dood-proxy/releases/latest/download
  local archive=dood-linux-amd64.tar.gz
  local bin
  bin=$(dirname "${target:?}")
  mkdir -p "${bin:?}"
  tmp=$(mktemp -d "${bin:?}/.dood.XXXXXXXX")
  trap 'rm -r -- "${tmp:?}"' EXIT
  (
    cd "${tmp:?}"
    for file in "${archive:?}" "${archive:?}.sha256"; do
      curl --proto '=https' -fsSL --retry 3 -o "${file:?}" "${url:?}/${file:?}"
    done
    digest=$(sha256sum "${archive:?}")
    if [[ ${digest:?} != "$(<"${archive:?}.sha256")" ]]; then
      echo "Checksum mismatch for ${archive:?}" >&2
      exit 1
    fi
    tar -xzf "${archive:?}" --no-same-owner dood
    chmod 755 dood
    ./dood version
    mv -fT dood "${target:?}"
  )

  if [[ $0 == dood-update ]]; then
    echo "If running, use '${target:?} restart' to activate the new binary. This replaces sockets."
    return
  fi
  local cfg="${config:?}/config.yaml"
  if [[ ! -e ${cfg:?} ]]; then
    (
      umask 077
      mkdir -p "${config:?}"
      set -C
      cat >"${cfg:?}" <<YAML
engine: ${engine:?}
directory: ${runtime:?}
roles:
  developer:
    create: true
sandboxes:
  a:
    roles: []
YAML
    )
  fi
  echo "Config: ${cfg:?}"
  echo "Start: ${target:?} start"
}

install_dood "$@"
