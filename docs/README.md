# dood

```sh
dood start ./config.yaml
dood reload                # 권한 변경, grants 대상 재생성. 소켓 유지
dood restart               # engine·directory 변경. 소켓 교체
dood update && dood restart
dood status
dood stop
```

## config.yaml

```yaml
engine: /run/user/1000/docker.sock          # rootful은 /run/docker.sock
directory: /nas/storage1/.volume/ai-control/dood

roles:
  mcp-manager:
    manage: [akasha, internal-mcp-server]  # 컨테이너명 또는 Compose 프로젝트명. 삭제·pull·build·자동 재시작 허용
    networks: [shared-bridge]              # 기존 네트워크에 연결만 허용

  operator:
    grants:                                # 기존 컨테이너 ID에 고정
      - targets: [postgres, redis]
        allow: [logs]
      - targets: [api]
        allow: [logs, exec, start, stop, restart]  # 수동 재시작

  developer:
    create: true                           # 자체 컨테이너·네트워크·볼륨 관리, pull·build
    # permissions: [container.restart-policy]  # 개발 컨테이너도 자동 재시작 허용
  builder:
    permissions: [image.inspect, image.pull, image.build]

sandboxes:
  omc:                                     # <directory>/omc/docker.sock
    roles: [mcp-manager]                   # [mcp-manager, operator]로 권한 합산
    parent: omc                            # 실제 부모 컨테이너명. 기본값은 샌드박스명
    share: [/playground]                   # 부모 안의 bind 경로 → 자식에 재마운트

services:                                  # v0.2.0 미지원. 호스트 경로는 미리 생성
  akasha:                                  # manage에 등록한 이름
    secrets:
      - /etc/dood/secrets/api_key:/run/secrets/api_key  # 파일 ro, exec로 읽기 가능
    volumes:
      - /nas/storage1/akasha/data:/app/data             # 디렉터리 rw, 재생성해도 유지
```

## 에이전트 연결 · Compose

```yaml
volumes:
  - /nas/storage1/.volume/ai-control/dood/omc:/dood:ro
environment:
  DOCKER_HOST: unix:///dood/docker.sock
```

## 에이전트에서 배포

```sh
docker run -d --name akasha --restart unless-stopped --network shared-bridge -v /playground/src:/src:ro akasha:latest
# 또는 Compose. 자동 마운트는 프로젝트명과 서비스 키가 모두 akasha일 때 적용
# compose.yaml → services.akasha.restart: unless-stopped
docker compose -p akasha up -d --build
```

[개별 권한 목록](../CONFIG.md#individual-permissions) · [설정 예시](../example.yaml)
