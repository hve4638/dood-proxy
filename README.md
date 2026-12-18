# dood

호스트에서 실행. 샌드박스에는 전용 소켓 디렉터리만 연결한다.
원본 Docker 소켓까지 연결하면 권한 제한이 소용없다.

## 호스트

처음 한 번. Go 1.25.13 이상. pull과 build는 호스트에서 한다.

```sh
CGO_ENABLED=0 go build -o dood .
docker pull docker:cli
docker pull busybox:1.37
mkdir -m 700 /tmp/dood-demo
mkdir /tmp/dood-demo/work
echo hello > /tmp/dood-demo/work/message
cp example.yaml /tmp/dood-demo/policy.yaml
```

rootless면 아래 출력에서 `unix://`를 뺀 경로를 복사한 설정의 `engine`에 넣는다.
`DOCKER_HOST`를 따로 지정했으면 그 값을 기준으로 한다.

```sh
docker context inspect --format '{{.Endpoints.docker.Host}}'
```

호스트에서 dood 실행.

```sh
./dood /tmp/dood-demo/policy.yaml
```

다른 터미널에서 샌드박스를 띄운다.

```sh
docker run --rm -it --name agent-a \
  --mount type=bind,src=/tmp/dood-demo/sockets/a,dst=/dood,readonly \
  --mount type=bind,src=/tmp/dood-demo/work,dst=/work \
  -e DOCKER_HOST=unix:///dood/docker.sock \
  -w /work docker:cli sh
```

기존 에이전트에는 위 마운트 두 개와 `DOCKER_HOST`를 적용한다.
소켓은 0600이다. 접근이 안 되면 호스트에서 본 샌드박스 사용자의 UID와 dood 실행 계정의 UID를 확인한다.

## 샌드박스에서 확인

```sh
docker run --rm -v /work:/data:ro busybox:1.37 cat /data/message
docker run -d --name db busybox:1.37 sleep 300
docker ps
docker exec db echo ok
docker rm -f db

# 거부되어야 함
docker run --rm -v /tmp:/data:ro busybox:1.37 ls /data
```

`docker ps`에는 이 소켓의 자식만 나온다. 여기서 만든 `db`는 호스트에선 `dood-a__db`다.
샌드박스나 dood가 종료돼도 자식은 남는다. 같은 소켓 키를 재사용하면 이전 자식도 관리할 수 있다.

## 권한 변경

호스트에서 `/tmp/dood-demo/policy.yaml`을 수정하고 dood를 재시작한다.
[example.yaml](example.yaml) 기준으로 a는 자식을 만들 수 있고 b는 권한이 없다.

예를 들어 a에 DB 로그 조회를 추가하려면 `db-reader`의 `targets`를 실제 컨테이너 이름으로 바꾸고
`sandboxes.a.roles`를 `[developer, db-reader]`로 바꾼다.
기존 서비스는 목록에 안 나오므로 `docker logs postgres`처럼 이름을 직접 쓴다.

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
