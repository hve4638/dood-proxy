# dood

dood는 Docker 데몬이 실행되는 Linux 호스트에서 띄운다.
대상 호스트에는 실행 파일과 YAML 설정 파일만 있으면 된다. Go는 빌드할 때만 필요하다.

## 빌드 및 전송

대상 호스트에서 `uname -m`으로 CPU 아키텍처를 확인한다.
`x86_64`면 `GOARCH=amd64`, `aarch64`면 `GOARCH=arm64`를 쓴다.

빌드할 컴퓨터의 저장소 루트에서 실행한다. Go 1.25.13 이상이 필요하다.
`user@host`는 대상 호스트의 SSH 접속 정보로 바꾼다.

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o dood .
ssh user@host 'mkdir -p -m 700 dood-app'
scp dood example.yaml user@host:dood-app/
```

대상 호스트에서 직접 빌드할 때는 저장소 루트에서 `CGO_ENABLED=0 go build -o dood .`만 실행한다.
아래의 `cd ~/dood-app`은 생략한다.

## 대상 호스트에서 실행

Docker에 접근할 수 있는 계정으로 실행한다. 처음 한 번만 예제 설정을 복사한다.

```sh
cd ~/dood-app
chmod +x dood
cp -n example.yaml config.yaml
docker context inspect --format '{{.Endpoints.docker.Host}}'
```

`config.yaml`의 `engine`에는 소켓 주소에서 `unix://`를 뺀 절대 경로를 적는다.
예제는 rootful 기본값인 `/var/run/docker.sock`을 쓴다.
rootless라면 보통 `/run/user/1000/docker.sock`처럼 사용자 ID가 들어간다.
`DOCKER_HOST`를 따로 지정했다면 그 주소를 기준으로 한다.

기존 에이전트에 연결하려면 `sandboxes.a.parent`에 실제 컨테이너 이름을 적는다.
`sandboxes.a.share`에는 에이전트 안의 작업 공간 마운트 경로를 적는다.
샌드박스에서는 pull과 build를 할 수 없으므로 필요한 이미지는 호스트에서 준비한다.

아래 준비 명령은 [예제 설정](example.yaml)으로 테스트할 때만 실행한다.

```sh
docker pull docker:cli
docker pull busybox:1.37
mkdir -m 700 /tmp/dood-demo
mkdir /tmp/dood-demo/work
echo hello > /tmp/dood-demo/work/message
```

대상 호스트에서 dood를 실행한다. 이 터미널은 열어 둔다.

```sh
./dood config.yaml
```

## 에이전트 연결

기존 에이전트에는 Docker CLI가 필요하다. 아래 예시에서 소켓 디렉터리 마운트와 `DOCKER_HOST`만 적용한다.
원본 Docker 소켓은 연결하지 않는다.

예제를 테스트하려면 대상 호스트의 다른 터미널에서 실행한다.

```sh
docker run --rm -it --name agent-a \
  --mount type=bind,src=/tmp/dood-demo/sockets/a,dst=/dood,readonly \
  --mount type=bind,src=/tmp/dood-demo/work,dst=/work \
  -e DOCKER_HOST=unix:///dood/docker.sock \
  -w /work docker:cli sh
```

소켓은 0600이다. 접근이 안 되면 호스트에서 본 샌드박스 사용자의 UID와 dood 실행 계정의 UID를 확인한다.

## 테스트용 샌드박스에서 확인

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

대상 호스트에서 `config.yaml`을 수정하고 dood를 재시작한다.
전체 설정 항목과 기본값은 [CONFIG.md](CONFIG.md)에 있다.
[example.yaml](example.yaml) 기준으로 a는 자식을 만들 수 있고 b는 권한이 없다.

예를 들어 a에 DB 로그 조회를 추가하려면 `db-reader`의 `targets`를 실제 컨테이너 이름으로 바꾸고
`sandboxes.a.roles`를 `[developer, db-reader]`로 바꾼다.
기존 서비스는 목록에 안 나오므로 `docker logs postgres`처럼 이름을 직접 쓴다.

특정 이름으로만 생성과 삭제를 허용하려면 `roles: [mcp-manager]`만 배정한다.
예제의 `manage: [internal-mcp-server]`는 호스트에서도 같은 이름을 쓴다.
대상이 없어도 시작할 수 있고, 호스트가 같은 이름으로 만든 컨테이너도 삭제할 수 있다.
`developer`를 함께 배정하면 다른 이름의 자식도 만들 수 있다.

- 권한은 소켓별로 합산한다. `parent`는 공유 경로 조회에만 쓴다.
- `create: true`는 자식 컨테이너와 네트워크 관리, 로컬 이미지 inspect를 허용한다.
- `allow`에는 `logs`, `exec`, `start`, `stop`, `restart`를 넣을 수 있다. `exec`로 서비스 내부와 쓰기 가능한 마운트의 파일도 바꿀 수 있다.
- `targets`는 컨테이너 이름 또는 전체 ID다. 시작할 때 ID를 확정하므로 같은 이름으로 서비스를 다시 만들면 dood도 재시작한다.
- `share`에는 부모 안의 bind 마운트 지점을 적는다. 예를 들어 `/work/src`는 호스트의 `/tmp/dood-demo/work/src`에 해당한다. 하위 경로는 미리 만들어 둔다.
- 구형 JSON 설정은 모든 샌드박스에 자식 생성 권한을 준다.

## 제약

- named volume, privileged, 전역 prune은 막혀 있다. Compose는 로컬 이미지와 bind를 쓰는 기본 up/down을 지원한다.
- 공유 경로의 읽기 전용 설정을 유지한다. 하위 경로의 심볼릭 링크는 거부하지만 검사 직후 경로가 바뀌면 막지 못한다.
- 기본 브리지, 호스트 포트, 이미지 정보를 공유한다. CPU, 메모리, 디스크 총량 제한은 없다.
