#!/usr/bin/env bash
# Only for a disposable local Engine rooted below /tmp/dood-*. See README.
set -euo pipefail
base=$(realpath "${1:?usage: integration.sh TEST_DIRECTORY BINARY}")
binary=$(realpath "${2:?missing binary}")
if (( $# != 2 )) && [[ ${3:?} != host ]]; then
  echo "Run the proxy on the Docker host: integration.sh TEST_DIRECTORY BINARY" >&2
  exit 1
fi
[[ ${base:?} =~ ^/tmp/dood-[a-zA-Z0-9.-]+$ && -S ${base:?}/engine.sock ]]
engine() { docker --host "unix://${base:?}/engine.sock" "$@"; }
root=$(engine info --format '{{.DockerRootDir}}')
[[ ${root:?} == "${base:?}/"* ]]
engine image inspect dood-test:local >/dev/null
tmp=$(mktemp -d "${base:?}/case.XXXXXXXX")
tag=$(basename "${tmp:?}" | tr '[:upper:].' '[:lower:]-')
a() { docker --host "unix://${tmp:?}/sockets/${tag:?}-a/docker.sock" "$@"; }
b() { docker --host "unix://${tmp:?}/sockets/${tag:?}-b/docker.sock" "$@"; }
reader() { docker --host "unix://${tmp:?}/sockets/${tag:?}-reader/docker.sock" "$@"; }
manager() { docker --host "unix://${tmp:?}/sockets/${tag:?}-manager/docker.sock" "$@"; }
deny() {
  if "$@" >"${tmp:?}/error" 2>&1 || ! grep -q 'dood:' "${tmp:?}/error"; then
    cat "${tmp:?}/error" >&2
    echo "Expected proxy refusal: $*" >&2
    exit 1
  fi
}
mkdir "${tmp:?}/work" "${tmp:?}/sockets"
echo marker > "${tmp:?}/work/input"
mkdir "${tmp:?}/work/src"
echo nested > "${tmp:?}/work/src/input"
ln -s src "${tmp:?}/work/link"
svc="${tag:?}-svc"
managed="${tag:?}-mcp"
mkdir "${tmp:?}/persistent"
echo integration-token >"${tmp:?}/token"
shared="${tag:?}-shared"
engine network create "${shared:?}" >/dev/null
service=$(engine run -d --name "${svc:?}" -v "${tmp:?}/work:/data:ro" dood-test:local sh -c 'echo ready; sleep 300')
engine network connect --alias peer "${shared:?}" "${service:?}"
parent=$(engine run -d -v "${tmp:?}/work:/work" dood-test:local sleep 300)
cat > "${tmp:?}/policy.yaml" <<YAML
engine: ${base:?}/engine.sock
directory: ${tmp:?}/sockets
services:
  ${managed:?}:
    secrets: ["${tmp:?}/token:/run/secrets/key"]
    volumes: ["${tmp:?}/persistent:/data"]
roles:
  developer:
    create: true
  persistent:
    permissions: [container.restart-policy]
  manager:
    manage: [${managed:?}]
    networks: [${shared:?}]
  viewer:
    grants:
      - targets: [${svc:?}]
        allow: [logs]
  diagnostic:
    grants:
      - targets: [${svc:?}]
        allow: [exec]
sandboxes:
  ${tag:?}-a:
    parent: "${parent:?}"
    share: [/work]
    roles: [developer, viewer, diagnostic]
  ${tag:?}-b:
    parent: "${parent:?}"
    share: [/work]
    roles: [developer, persistent]
  ${tag:?}-reader:
    roles: [viewer]
  ${tag:?}-manager:
    roles: [manager]
YAML
start_proxy() {
  "${binary:?}" "${tmp:?}/policy.yaml" 2>>"${tmp:?}/proxy.log" &
  pid=$!
  for i in {1..50}; do
    if a version >/dev/null 2>&1 && b version >/dev/null 2>&1 && reader version >/dev/null 2>&1 && manager version >/dev/null 2>&1; then return; fi
    sleep .1
  done
  echo "Proxy failed: ${tmp:?}" >&2
  exit 1
}
stop_proxy() {
  kill -TERM "${pid:?}"
  wait "${pid:?}"
}
start_proxy
trap stop_proxy EXIT
deny manager create dood-test:local echo unexpected
deny manager create --name "${managed:?}-other" dood-test:local echo unexpected
deny manager create --name "${managed:?}" -v /etc:/etc-test dood-test:local echo unexpected
deny manager network create "${tag:?}-unwanted"
deny manager volume create "${tag:?}-unwanted"
deny manager network create --label com.docker.compose.project=other "${tag:?}-other"
deny manager create --name other --label com.docker.compose.project=other dood-test:local echo unexpected
deny manager stop "${service:?}"
deny b run --rm --network "${shared:?}" dood-test:local echo unexpected
deny manager network rm "${shared:?}"
deny manager network connect "${shared:?}" "${service:?}"
[[ $(manager network inspect -f '{{len .Containers}}' "${shared:?}") == 0 ]]
manager run --rm --name "${managed:?}" --network "${shared:?}" dood-test:local ping -c 1 peer >/dev/null
mid=$(manager run -d --restart unless-stopped --name "${managed:?}" dood-test:local sh -c 'echo ready; sleep 300')
[[ $(engine inspect -f '{{.HostConfig.RestartPolicy.Name}}' "${mid:?}") == unless-stopped ]]
manager network connect "${shared:?}" "${managed:?}"
manager exec "${managed:?}" ping -c 1 peer >/dev/null
[[ $(manager exec "${managed:?}" cat /run/secrets/key) == integration-token ]]
[[ $(manager inspect "${managed:?}") != *integration-token* ]]
if manager exec "${managed:?}" sh -c 'echo changed > /run/secrets/key'; then exit 1; fi
manager exec "${managed:?}" sh -c 'echo preserved > /data/value'
deny manager network disconnect "${shared:?}" "${managed:?}"
[[ $(engine inspect -f '{{.Name}}' "${mid:?}") == "/${managed:?}" ]]
[[ $(manager ps --format '{{.Names}}') == "${managed:?}" ]]
[[ $(manager logs "${managed:?}") == ready && $(manager exec "${managed:?}" echo ok) == ok ]]
manager stop -t 0 "${managed:?}" >/dev/null
manager start "${managed:?}" >/dev/null
manager restart -t 0 "${managed:?}" >/dev/null
engine rename "${mid:?}" "${managed:?}-old"
deny manager rm -f "${mid:?}"
[[ -z $(manager ps -aq) ]]
engine run -d --name "${managed:?}" dood-test:local sleep 300 >/dev/null
[[ $(manager exec "${managed:?}" echo replacement) == replacement ]]
manager rm -f "${managed:?}" >/dev/null
[[ $(manager run --rm --name "${managed:?}" dood-test:local cat /data/value) == preserved ]]
engine rm -f "${mid:?}" >/dev/null

# No registry is required. Use the test image in the same disposable engine.
mkdir "${tmp:?}/app"
cat >"${tmp:?}/app/Dockerfile" <<'EOF'
FROM dood-test:local
COPY marker /marker
RUN ["cat", "/marker"]
CMD ["sleep", "300"]
EOF
echo first >"${tmp:?}/app/marker"
manager build -q -t "${managed:?}:test" "${tmp:?}/app"
deny manager buildx prune -af
deny reader build -q -t "${managed:?}:forbidden" "${tmp:?}/app"
cat >"${tmp:?}/app/compose.yaml" <<EOF
services:
  ${managed:?}:
    build: .
    restart: unless-stopped
    volumes: ["state:/state"]
    networks: [default, shared]
networks:
  shared:
    external: true
    name: ${shared:?}
volumes:
  state:
EOF
project() { manager compose -p "${managed:?}" -f "${tmp:?}/app/compose.yaml" "$@"; }
project build
project up -d
project exec -T "${managed:?}" ping -c 1 peer >/dev/null
project exec -T "${managed:?}" sh -c 'cat /marker > /state/data'
[[ $(project exec -T "${managed:?}" cat /run/secrets/key) == integration-token ]]
first=$(project ps -q "${managed:?}")
[[ $(engine inspect -f '{{.HostConfig.RestartPolicy.Name}}' "${first:?}") == unless-stopped ]]
project up -d -t 0
[[ $(project ps -q "${managed:?}") == "${first:?}" ]]
echo second >"${tmp:?}/app/marker"
project up -d --build -t 0
[[ $(project ps -q "${managed:?}") != "${first:?}" ]]
[[ $(project exec -T "${managed:?}" cat /marker) == second && $(project exec -T "${managed:?}" cat /state/data) == first ]]
[[ $(project exec -T "${managed:?}" cat /data/value) == preserved ]]
deny b stop "$(project ps -q "${managed:?}")"
deny b volume inspect "${managed:?}_state"
project down -v -t 0
[[ $(cat "${tmp:?}/persistent/value") == preserved && $(cat "${tmp:?}/token") == integration-token ]]
engine network inspect "${shared:?}" >/dev/null
[[ -z $(manager volume ls -q) && -z $(manager ps -aq) ]]
b volume create data
a run --rm -v data:/data dood-test:local sh -c 'echo private > /data/test'
b run --rm --mount type=volume,src=data,dst=/data dood-test:local sh -c 'test ! -e /data/test'
a volume rm data
b volume rm data

deny a create --restart always dood-test:local sleep 300
aid=$(a run -d --name db dood-test:local sleep 300)
bid=$(b run -d --restart on-failure:3 --name db dood-test:local sh -c '
  if [ ! -f /started ]; then echo first > /started; exit 1; fi
  sleep 300')
[[ $(engine inspect -f '{{.HostConfig.RestartPolicy.MaximumRetryCount}}' "${bid:?}") == 3 ]]
for i in {1..50}; do
  if [[ $(engine inspect -f '{{.RestartCount}} {{.State.Status}}' "${bid:?}") == "1 running" ]]; then break; fi
  sleep .1
done
[[ $(engine inspect -f '{{.RestartCount}} {{.State.Status}}' "${bid:?}") == "1 running" ]]
[[ ${aid:?} != "${bid:?}" && $(a ps --format '{{.Names}}') == db ]]
[[ $(a ps -lq --no-trunc) == "${aid:?}" ]]
deny a stop "${bid:?}"
deny a rm -f "${svc:?}"
deny b logs "${svc:?}"
[[ $(reader logs "${svc:?}") == ready ]]
deny reader exec "${svc:?}" echo unexpected
deny reader stop "${service:?}"
deny reader create dood-test:local echo unexpected
deny reader network create "${tag:?}-unwanted"
deny a run --privileged dood-test:local echo unexpected
deny a run -v /etc:/etc-test dood-test:local echo unexpected
deny a system prune -af --volumes
[[ $(a logs "${svc:?}") == ready && $(a exec "${svc:?}" cat /data/input) == marker ]]
[[ $(echo stdin | a exec -i "${svc:?}" cat) == stdin ]]
a exec -t "${svc:?}" echo tty | grep -q tty
result=0
a exec "${svc:?}" sh -c 'exit 7' || result=$?
[[ ${result:?} == 7 ]]
[[ $(a run --rm -v /work:/data:ro dood-test:local cat /data/input) == marker ]]
[[ $(a run --rm --mount type=bind,src=/work,dst=/data,readonly dood-test:local cat /data/input) == marker ]]
[[ $(a run --rm -v /work/src/input:/data:ro dood-test:local cat /data) == nested ]]
deny a create --mount type=bind,src=/work/link,dst=/data,readonly dood-test:local echo unexpected
deny a create -v /work/link/input:/data:ro dood-test:local echo unexpected
deny a create -v /work/missing:/data:ro dood-test:local echo unexpected
check=$(a create -v /work/src:/data:ro dood-test:local cat /data/input)
mv "${tmp:?}/work/src" "${tmp:?}/work/renamed"
ln -s renamed "${tmp:?}/work/src"
deny a start "${check:?}"
a rm "${check:?}" >/dev/null
stop_proxy
start_proxy
[[ $(a inspect -f '{{.Id}}' db) == "${aid:?}" ]]
mapfile -t ids < <(a ps -aq --no-trunc)
[[ ${#ids[@]} == 1 && ${ids[0]:?} == "${aid:?}" ]]
a rm -f "${ids[@]:?}" >/dev/null
compose() {
  "${1:?}" compose -p same -f - "${@:2}" <<'YAML'
services:
  api:
    image: dood-test:local
    container_name: api
    volumes: ["/work:/data:ro"]
    command: ["sleep", "300"]
  db:
    image: dood-test:local
    command: ["sleep", "300"]
YAML
}
compose a up -d
compose b up -d
compose a ps
compose a logs
[[ $(a exec api cat /data/input) == marker ]]
a exec api ping -c 1 db >/dev/null
compose a down -t 0
[[ -z $(a ps -aq) ]]
b exec api ping -c 1 db >/dev/null
[[ $(engine inspect -f '{{.State.Running}}' "${bid:?}") == true ]]
[[ $(engine exec "${service:?}" cat /data/input) == marker ]]
compose b down -t 0
engine rename "${service:?}" "${svc:?}-old"
replacement=$(engine run -d --name "${svc:?}" dood-test:local sh -c 'echo replacement; sleep 300')
[[ $(reader logs "${svc:?}") == ready ]]
deny reader logs "${replacement:?}"
socket="${tmp:?}/sockets/${tag:?}-reader/docker.sock"
inode=$(stat -c %i "${socket:?}")
kill -HUP "${pid:?}"
for i in {1..50}; do
  if [[ $(reader logs "${svc:?}") == replacement ]]; then break; fi
  sleep .1
done
[[ $(reader logs "${svc:?}") == replacement && $(stat -c %i "${socket:?}") == "${inode:?}" ]]
engine rm -f "${bid:?}" "${parent:?}" "${service:?}" "${replacement:?}" >/dev/null
engine network rm "${shared:?}" >/dev/null
echo "PASS host ${root:?}"
