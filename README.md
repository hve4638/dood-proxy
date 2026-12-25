# dood

Docker 데몬이 있는 Linux 호스트에서 실행한다. 컨테이너에는 dood가 만든 소켓을 연결한다.

## 설치

설치 스크립트는 GitHub의 최신 Linux x86-64 릴리스를 받는다. 첫 릴리스 전에는 아래의 직접 빌드 방법을 쓴다.
Bash, curl, GNU coreutils, tar, gzip이 필요하다.
시작과 중지 명령은 systemd와 외부 `kill` 명령을 쓴다.

일반 계정에서 설치한다.

```sh
curl -fsSL https://raw.githubusercontent.com/hve4638/dood-proxy/main/install.sh | bash
```

시스템 전체에 설치하려면 다음 명령을 쓴다.

```sh
curl -fsSL https://raw.githubusercontent.com/hve4638/dood-proxy/main/install.sh | sudo bash
```

| 실행 계정 | 실행 파일 | 기본 설정 | 기본 소켓 디렉터리 |
|---|---|---|---|
| 사용자 | `~/.local/bin/dood` | `~/.config/dood/config.yaml` | `/run/user/<UID>/dood` |
| root | `/usr/local/bin/dood` | `/etc/dood/config.yaml` | `/run/dood` |

`XDG_CONFIG_HOME`을 지정하면 사용자 설정은 그 아래 `dood/config.yaml`에 저장된다.
설치 경로가 PATH에 없으면 설치 마지막에 출력된 전체 경로를 쓴다.
Debian, Red Hat 계열, NixOS에서 같은 설치 스크립트를 쓴다. 패키지 관리자와 셸 설정은 건드리지 않는다.

## 설정과 실행

설치 시 기존 설정을 유지한다. 처음 만든 설정의 샌드박스 `a`에는 권한이 없다.
설정 파일에서 `engine`이 사용할 Docker 소켓인지 확인한다.

```sh
docker context inspect --format '{{.Endpoints.docker.Host}}'
```

출력에서 `unix://`를 뺀 절대 경로를 쓴다. `DOCKER_HOST`를 따로 지정했다면 그 값을 기준으로 한다.
rootless Docker는 보통 `/run/user/1000/docker.sock`, rootful Docker는 `/run/docker.sock`을 쓴다.
dood 실행 계정이 해당 소켓에 접근할 수 있어야 한다.

예를 들어 에이전트가 자체 컨테이너를 만들게 하려면 처음 만든 설정에서 `roles: []`를 `roles: [developer]`로 바꾼다.
기존 설정 파일을 쓰려면 `dood start ./config.yaml`처럼 경로를 지정한다.

| 작업 | 사용자 | 시스템 |
|---|---|---|
| 시작 | `dood start` | `sudo /usr/local/bin/dood start` |
| 상태 | `dood status` | `sudo /usr/local/bin/dood status` |
| 설정 갱신 | `dood reload` | `sudo /usr/local/bin/dood reload` |
| 로그 | `journalctl --user -u dood -f` | `sudo journalctl -u dood -f` |
| 중지 | `dood stop` | `sudo /usr/local/bin/dood stop` |

`start`는 systemd 임시 서비스를 만든다. 터미널을 닫아도 계속 실행되지만 재부팅 후 자동으로 시작하지 않는다.
사용자 서비스는 마지막 로그인 세션이 끝날 때 종료될 수 있다.
포그라운드에서 직접 실행하려면 `dood ./config.yaml`을 쓴다.

## 업데이트

`dood update`는 GitHub 최신 릴리스의 SHA-256 체크섬을 확인하고 호출한 실행 파일을 교체한다.
시스템 설치는 `sudo /usr/local/bin/dood update`를 쓴다. `dood version`은 디스크에 있는 버전을 표시한다.

실행 중인 서비스에는 `dood restart` 또는 `sudo /usr/local/bin/dood restart`로 새 버전을 적용한다.
재시작하면 소켓 파일이 교체된다. 소켓 파일만 마운트한 컨테이너는 새 파일을 다시 마운트해야 한다.
설정만 바꿨을 때는 `dood reload`를 쓴다.

## 에이전트 연결

에이전트에 Docker CLI가 필요하다. 빌드에는 Buildx, Compose에는 Compose 플러그인도 필요하다.
다음 명령은 사용자 모드의 기본 소켓 디렉터리를 쓴다. 시스템 모드라면 `src=/run/dood/a`를 쓴다.

```sh
docker run --rm -it --name agent-a \
  --mount "type=bind,src=/run/user/$(id -u)/dood/a,dst=/dood,readonly" \
  -e DOCKER_HOST=unix:///dood/docker.sock docker:cli sh
```

소켓 권한은 0600이다. 접근이 안 되면 호스트에서 본 에이전트의 UID와 dood 실행 계정의 UID를 확인한다.

## 직접 빌드와 테스트

Go 1.25.13 이상이 필요하다. 릴리스 전에는 저장소 루트에서 다음 명령으로 테스트할 수 있다.
[예제 설정](example.yaml)은 rootful Docker의 기본 소켓을 쓴다. 필요하면 복사한 설정에서 `engine`을 수정한다.

```sh
CGO_ENABLED=0 go build -o dood .
cp -n example.yaml config.yaml
mkdir -m 700 /tmp/dood-demo
mkdir /tmp/dood-demo/work
echo hello > /tmp/dood-demo/work/message
./dood start ./config.yaml
```

이미 dood가 실행 중이면 이 테스트에 별도 호스트를 사용하거나 `./dood ./config.yaml`로 포그라운드에서 실행한다.
테스트용 샌드박스를 시작한다.

```sh
docker run --rm -it --name agent-a \
  --mount type=bind,src=/tmp/dood-demo/sockets/a,dst=/dood,readonly \
  --mount type=bind,src=/tmp/dood-demo/work,dst=/work \
  -e DOCKER_HOST=unix:///dood/docker.sock \
  -w /work docker:cli sh
```

샌드박스 안에서 확인한다.

```sh
docker run --rm -v /work:/data:ro busybox:1.37 cat /data/message
docker run -d --name db busybox:1.37 sleep 300
docker ps
docker exec db echo ok
docker rm -f db

# 거부되어야 함
docker run --rm -v /tmp:/data:ro busybox:1.37 ls /data
```

첫 명령은 `hello`, `docker exec`는 `ok`를 출력한다. 마지막 명령은 공유 경로 밖이라 거부된다.
`docker ps`에는 이 소켓의 자식만 나온다. 여기서 만든 `db`는 호스트에선 `dood-a__db`다.
샌드박스나 dood가 종료돼도 자식은 남는다. 같은 소켓 키를 재사용하면 이전 자식도 관리할 수 있다.

## 권한 변경

호스트에서 실행 중인 서비스가 읽는 설정 파일을 수정한다. 사용자 모드에서는 다음 명령으로 적용한다.

```sh
dood reload
journalctl --user -u dood -n 10 --no-pager
```

`reload`는 systemd를 통해 dood에 SIGHUP을 보낸다. 포그라운드로 실행 중이면 프로세스에 직접 SIGHUP을 보낸다.
명령은 신호를 보내면 끝난다. 적용 결과는 dood 로그에서 확인한다.
`configuration reloaded`가 나오면 다음 요청부터 새 권한을 쓴다.
`reload failed`가 나오면 모든 샌드박스가 기존 권한을 유지한다.
역할, `parent`, `share` 변경과 샌드박스 추가·삭제를 지원한다.
설정에 남아 있는 샌드박스는 기존 소켓, 진행 중인 요청, 열린 exec 세션을 유지한다.
삭제한 샌드박스의 소켓은 닫힌다. `engine`이나 `directory`를 변경하면 `dood restart`가 필요하다.

전체 설정 항목과 기본값은 [CONFIG.md](CONFIG.md)에 있다.
[example.yaml](example.yaml) 기준으로 a는 자식을 만들 수 있고 b는 권한이 없다.

예를 들어 a에 DB 로그 조회를 추가하려면 `db-reader`의 `targets`를 실제 컨테이너 이름으로 바꾸고
`sandboxes.a.roles`를 `[developer, db-reader]`로 바꾼다.
기존 서비스는 목록에 안 나오므로 `docker logs postgres`처럼 이름을 직접 쓴다.

예제의 `mcp-manager`는 `internal-mcp-server`라는 컨테이너와 같은 이름의 Compose 프로젝트를 관리한다.
호스트에서 직접 만든 동명 컨테이너도 삭제할 수 있다. 프로젝트 이름은 `-p`로 지정한다.

```sh
docker compose -p internal-mcp-server up -d --build
docker compose -p internal-mcp-server down
```

### 호스트의 기존 네트워크에 연결

호스트에서 `docker network ls`로 실제 이름을 확인한다. 에이전트가 쓰는 역할에 `networks`를 추가한 뒤 `dood reload`를 실행한다.

```yaml
roles:
  mcp-manager:
    manage: [internal-mcp-server, akasha]
    networks: [shared-bridge]
```

새 컨테이너는 `docker run --name akasha --network shared-bridge IMAGE`로 연결한다.
이 샌드박스에서 이미 만든 `akasha`는 `docker network connect shared-bridge akasha`로 연결할 수 있다.
Compose에서는 해당 네트워크에 `external: true`와 `name: shared-bridge`를 지정한다.

연결한 컨테이너는 같은 네트워크의 다른 서비스와 통신할 수 있다.
네트워크 삭제와 연결 해제는 차단한다. 설정에서 이름을 빼도 이미 연결된 컨테이너는 그대로 남는다.

### 권한 요약

- 권한은 소켓별로 합산한다. `parent`는 공유 경로 조회에만 쓴다.
- `create: true`는 샌드박스 안에서 이름 제한 없이 컨테이너, 네트워크, 볼륨을 관리한다.
- `create: true`와 `manage` 모두 이미지 조회, 다운로드, Dockerfile 빌드를 포함한다.
- 개별 작업만 허용하려면 `permissions: [image.inspect, image.pull]`처럼 지정한다.
- `allow`에는 `logs`, `exec`, `start`, `stop`, `restart`를 넣을 수 있다. `exec`로 서비스 내부와 쓰기 가능한 마운트의 파일도 바꿀 수 있다.
- `targets`는 컨테이너 이름 또는 전체 ID다. 같은 이름으로 서비스를 다시 만들면 `reload`로 ID를 갱신한다.
- `share`에는 부모 안의 bind 마운트 지점을 적는다. 예를 들어 `/work/src`는 호스트의 `/tmp/dood-demo/work/src`에 해당한다. 하위 경로는 미리 만들어 둔다.
- 구형 JSON 설정은 모든 샌드박스에 자식 생성 권한을 준다.

## 제약

- 이미지 태그와 빌드 캐시는 호스트와 공유한다. pull과 build는 다른 서비스가 쓰는 태그도 변경할 수 있다.
- 기본 Docker BuildKit과 옵션 없는 local named volume을 지원한다. privileged, 전역 prune, 임의 볼륨 드라이버는 차단한다.
- 공유 경로의 읽기 전용 설정을 유지한다. 하위 경로의 심볼릭 링크는 거부하지만 검사 직후 경로가 바뀌면 막지 못한다.
- 기본 브리지, 호스트 포트, 이미지 정보를 공유한다. CPU, 메모리, 디스크 총량 제한은 없다.
