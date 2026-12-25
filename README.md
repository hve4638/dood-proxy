# dood

에이전트 컨테이너마다 Docker 권한을 제한하는 소켓 프록시다.

## 설치

Docker와 systemd가 있는 Linux x86-64 호스트에서 실행한다.

```sh
curl -fsSL https://raw.githubusercontent.com/hve4638/dood-proxy/main/install.sh | bash
```

## [설정](docs/README.md)

- `engine` — 호스트 Docker 소켓 경로
- `directory` — 샌드박스별 소켓을 만들 디렉터리
- `roles` — 역할별 권한
  - `create` — 자체 컨테이너·네트워크·볼륨 관리 및 이미지 조회·다운로드·빌드
  - `manage` — 관리할 컨테이너·Compose 프로젝트 이름 목록
  - `networks` — 연결을 허용할 외부 네트워크 목록
  - `permissions` — 개별 작업 권한 목록
  - `grants` — 기존 컨테이너별 권한
    - `targets` — 대상 컨테이너 이름 또는 전체 ID 목록
    - `allow` — 허용할 작업 목록
- `sandboxes` — 소켓별 접근 설정
  - `roles` — 부여할 역할 목록
  - `parent` — 공유 경로를 조회할 부모 컨테이너
  - `share` — 자식에게 공유할 부모 컨테이너의 바인드 마운트 경로
- `services` — 서비스별 자동 마운트
  - `secrets` — 읽기 전용 시크릿 파일
  - `volumes` — 읽기·쓰기 가능한 영구 데이터 디렉터리
