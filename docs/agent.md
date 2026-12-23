# OpenCode 에이전트 운영 안내

배포 워크플로는 `AGENT_VARIANT=enabled`로 OpenCode와 GitHub CLI를 포함한 이미지를 만든다. 이 이미지는 `AGENT_ENABLED=true`가 기본이라 별도 설정 없이 에이전트를 시작하고, 기본 이미지(`disabled`)는 `AGENT_ENABLED=false`다. 코드 기본값은 `false`이므로 이미지 밖에서 실행할 때는 `AGENT_ENABLED=true`를 명시한다. 로컬 이미지는 `docker build --build-arg AGENT_VARIANT=enabled .`로 만든다.

기본 모델은 OpenRouter의 `~deepseek/deepseek-flash-latest`이다. 이 별칭은 최신 DeepSeek Flash 모델을 가리키며 실제 요청을 처리한 모델의 요금이 적용된다. OpenCode 전체 ID는 `openrouter/~deepseek/deepseek-flash-latest`이다. 에이전트 전용 OpenRouter 키를 사용하며, ops reminder의 `openrouter_key`와는 별개다.

운영팀 채널(`admin_2026_channel_id`)과 그 스레드는 [운영팀 에이전트](ops-agent.md)가 켜져 있으면 그쪽에서 답한다. 이 문서는 나머지 채널의 멘션 기반 에이전트를 설명한다.

**지금 배포 이미지에서는 멘션 응답이 꺼져 있다(`AGENT_MENTIONS=false`).** OpenCode는 계속 실행되지만 운영팀 에이전트가 맡긴 코드·PR 질문만 처리한다. 다시 켜려면 배포 환경변수에 `AGENT_MENTIONS=true`를 넣는다. 아래의 멘션 사용법은 켰을 때의 동작이다. 꺼져 있으면 다른 채널에서 멘션하거나 DM에서 봇을 태그해도 답하지 않는다.

## 실행 구조와 사용법

```text
컨테이너 1개 (메모리 제한은 아래 프로세스들의 합계)
  Go Discord 봇
    └─ opencode serve --hostname 127.0.0.1 --port 0
         └─ OPENCODE_MODEL(기본 openrouter/~deepseek/deepseek-flash-latest)로 조사
```

봇이 OpenCode를 자식 프로세스로 시작하고, 생성된 로컬 주소와 인증 비밀번호를 메모리에서 받아 HTTP로 호출한다.
별도 Node/Python 중계, 공개 포트, Actions 분석 작업, OpenCode 전용 컨테이너는 필요 없다.
서버 비밀번호와 모델 응답 원문은 시작 로그에 출력하지 않는다. 종료 시 봇이 시작한 OpenCode도 종료한다.

- 서버: 봇이 접근할 수 있는 **모든 채널과 스레드에서** 봇 계정을 `@봇이름`으로 멘션한다. 채널 ID 설정은 필요 없다. 로그인한 봇의 사용자 ID와 메시지의 멘션 ID 목록을 비교한다.
- 스레드를 새로 만들지 않고 **멘션한 곳에서 요청 메시지에 답장**한다. 일반·음성·스테이지 채널 채팅에서는 대화가 채널 단위로 이어지고, 매 호출 시 직전 메시지 최대 10개(각 2,000자까지) 중 이전 호출 이후 추가된 사람들의 대화를 문맥으로 전달한다. 기존 스레드에서 처음 호출하면 직전 메시지 최대 20개와 조회 가능한 원본 글을 읽는다.
- 특정 메시지에 답장하면서 멘션하면 답장 대상 메시지를 문맥 창 밖에 있어도 함께 전달한다.
- 내용 없이 멘션만 하면 앞선 대화를 보고 의도를 판단하도록 요청한다. 읽을 문맥이 없을 때만 요청 내용을 적어 달라고 안내한다.
- 채널·스레드에서는 **후속 요청도 매번 멘션**해야 한다. 멘션 없는 대화에는 응답하지 않는다. 후속 멘션 시 최근 20개 메시지 중 이전 호출 이후 추가된 사람들의 대화를 전달하고, 이전 에이전트 문맥은 같은 OpenCode 세션으로 이어 간다. 매 호출 사이 메시지가 20개를 넘으면 오래된 추가 대화는 누락될 수 있다.
- DM에서는 에이전트를 사용할 수 없다. DM에서 봇을 직접 태그하면 서버 채널에서 멘션해 달라는 안내만 보내고, 태그 없는 DM은 기존 DM 수신 확인 기능이 처리한다. 운영팀 에이전트의 [시험 모드](ops-agent.md)에 지정된 사람의 DM은 그 에이전트가 대신 받는다.
- 프롬프트에는 요청 작성자와 함께 호출된 서버 채널·스레드 이름(`현재 요청의 Discord 위치`)을 전달한다. 이름은 대화의 첫 요청 시점 값이며 이후 이름 변경은 반영하지 않는다.
- 봇·웹훅 메시지는 무시한다. 지정 채널 밖의 채널·스레드에서는 작업을 시작하지 않는다.
- 전체 동시 분석은 **1건**, 접수 가능한 실행·대기 요청 합계는 **32건**, 실행 제한은 요청당 **10분**이다. 진행 중 후속 요청은 대기한다.
- 지금은 텍스트 요청만 받는다. 첨부파일 자동 다운로드·문서 파싱은 구현하지 않았다.

예시:

```text
채널: @봇 dicoco에서 멘션을 처리하는 부분을 찾아줘
같은 채널: @봇 DM은 어디서 처리해?
```

봇이 있는 서버에서 메시지를 보낼 수 있는 사용자는 준비된 저장소를 조사할 수 있다. 현재 별도의 Discord 역할·사용자 허용 목록은 없다.

## 새 대화 시작

채널 대화는 마지막 요청·답변 뒤 **30분 동안 멘션이 없으면** 다음 멘션에서 자동으로 새 세션을 시작한다. 스레드는 한 주제로 보고 자동 초기화하지 않는다. 필요하면 채널이나 스레드에서 `@봇 /new`를 보내 그곳 대화의 OpenCode 세션을 즉시 초기화할 수 있다. 같은 채널·스레드는 여러 사용자가 공유하고, 다른 채널·스레드와는 분리된다.

초기화 명령도 요청 큐에서 순서대로 처리하므로 진행 중이거나 먼저 접수된 작업 뒤에 적용된다. `/new` 이후 요청은 새 세션에서 처리하며, 그 이전 스레드 기록을 다시 문맥에 넣지 않는다. Discord 메시지와 모델 설정은 유지한다. 초기화 자체는 모델을 호출하지 않는다.

## 모델

모델은 `OPENCODE_MODEL`로만 정한다. Discord에서 모델을 확인·변경하는 명령은 없으며, 바꾸려면 배포 환경변수를 수정하고 재시작한다. 봇 전체가 같은 모델을 쓰고, 각 요청 전에 해당 세션을 이 모델로 전환한다. 전환 API가 실패하면 다른 모델로 조용히 실행하지 않고 오류로 처리한다.

유료 모델도 지정할 수 있다. OpenRouter의 라우터 모델(`openrouter/auto` 등)은 표시 가격이 0이어도 실제로는 라우팅된 모델 요금이 청구될 수 있어 지정할 수 없다. `openrouter/free`만 허용한다. 지정 가능한 ID는 OpenCode의 `GET /api/model` 목록에서 활성·도구 호출 가능한 모델이다.

공식 [모델 안내](https://dev.opencode.ai/v2/docs/models/)와 [HTTP API](https://dev.opencode.ai/v2/docs/api)의 `GET /api/model`, `POST /api/session/{sessionID}/model`을 사용한다.

## 기본 프롬프트

[internal/opencode/agent.md](../internal/opencode/agent.md)에 디코코의 역할·말투·조사 및 리뷰 지침을 작성한다. 빌드 시 바이너리에 포함되고 새 OpenCode 세션을 만들 때 전달된다. 이 파일을 수정한 뒤 새 이미지를 빌드·배포하면 적용되며, 별도 Secret이나 파일 마운트는 필요 없다. 저장소 루트의 `AGENTS.md`는 개발용 가이드이고, 이 기본 프롬프트와는 별개다. 프롬프트를 수정해도 코드의 도구 권한 제한은 바뀌지 않는다.

## 환경변수 전체

| 설정 | 기본값 | 설명 |
|---|---|---|
| `DISCORD_TOKEN_FILE` | `/var/run/secrets/discord-bot/token` | 기존 봇 토큰이 들어 있는 파일. **토큰 값이 아니라 파일 경로**를 지정한다. |
| `AGENT_ENABLED` | `false` (`enabled` 이미지는 `true`) | `true`이면 OpenCode 에이전트를 실행한다. 배포에서 끄려면 `false`로 덮어쓴다. |
| `AGENT_MENTIONS` | `true` (`enabled` 이미지는 `false`) | 서버 채널의 멘션에 답한다. `false`면 OpenCode는 운영팀 에이전트와 자동 PR 리뷰에만 쓰인다. |
| `AGENT_ONLY` | `false` | `true`면 에이전트만 등록한다. 로컬 테스트 시 기존 Notion·게임 등의 설정 없이 에이전트만 실행하는 용도. |
| `AGENT_PR_REVIEW` | `false` | `true`면 서버 채널에 공유된 wafflestudio PR 링크를 자동 리뷰해 GitHub에 남긴다. `AGENT_ENABLED=true`일 때만 동작한다. 아래 "자동 PR 리뷰" 참고. |
| `OPENCODE_DIRECTORY` | 로컬 현재 디렉터리, 이미지 `/workspace/dicoco` | **OpenCode가 실행되는 환경 기준** 조사 대상 디렉터리. 로컬에서는 절대 경로로 변환한다. 외부 서버를 사용할 때도 그 서버의 절대 경로를 넣는다. |
| `OPENCODE_BINARY` | `opencode` | 봇이 실행할 OpenCode 2 실행 파일 경로. 이미지에는 빌드 시점의 공식 최신 v2가 설치된다. |
| `OPENCODE_MODEL` | 로컬 없음, 이미지 `openrouter/~deepseek/deepseek-flash-latest` | 봇 시작 시 선택할 모델의 전체 ID (`제공자ID/모델ID`). 유료 모델도 지정할 수 있다. OpenCode는 시작 직후 잠시 모델 목록이 비어 있으므로 최대 30초까지 기다린다. 도구 호출이 가능한 활성 모델이 아니면 시작을 실패 처리한다. 비우면 OpenCode 기본값을 사용한다. |
| `AGENT_SHELL` | 로컬 없음, 이미지 `/usr/local/libexec/agent-shell` | OpenCode가 명령을 실행할 제한 셸. 비우면 시스템 셸을 쓴다. 로컬 OpenCode에만 적용된다. |
| `OPENROUTER_API_KEY_FILE` | `/var/run/secrets/discord-bot/agent_openrouter_key` | 에이전트 전용 OpenRouter 키 파일. 봇이 읽어 로컬 OpenCode에 `OPENROUTER_API_KEY`로 전달한다. 기본 경로에 파일이 없으면 키 없이 시작하고, 직접 지정한 경로가 없거나 파일이 비어 있으면 시작을 실패 처리한다. `OPENCODE_URL`(외부 서버)과는 함께 쓸 수 없다. |
| `OPENCODE_URL` | 없음 | 비우면 봇이 로컬 OpenCode를 시작한다. 이미 띄운 서버를 쓰려는 경우에만 URL을 지정한다. 이 경우 서버 시작·종료는 외부에서 관리한다. |
| `OPENCODE_PASSWORD_FILE` | 없음 | 외부 서버의 비밀번호 파일. `OPENCODE_URL`과 함께 사용하며 Basic 인증의 사용자 이름은 `opencode`다. 봇이 시작하는 로컬 서버는 비밀번호를 자동으로 받으므로 설정하지 않는다. |
| `GITHUB_APP_ID_FILE` | `/var/run/secrets/discord-bot/github_app_id` | 기존 OCI Vault/ExternalSecret에서 마운트하는 GitHub App ID 파일. 현재 App ID 값은 `5490993`. |
| `GITHUB_APP_PRIVATE_KEY_FILE` | `/var/run/secrets/github-app/private-key.pem` | 별도 `dicoco-github-app` Kubernetes Secret에서 마운트하는 `.pem` 개인 키 파일. |
| `XDG_DATA_HOME` | 이미지 `/data/opencode/data` | OpenCode DB·세션 등 데이터 저장 경로. |
| `XDG_STATE_HOME` | 이미지 `/data/opencode/state` | OpenCode 상태·로그 저장 경로. |
| `XDG_CONFIG_HOME` | 이미지 `/data/opencode/config` | OpenCode 설정 저장 경로. |
| `XDG_CACHE_HOME` | 이미지 `/data/opencode/cache` | OpenCode 캐시 저장 경로. |

`AGENT_ONLY=false`이면 기존 Notion 등 기능의 Secret 파일도 기존과 같이 필요하다.
예전의 단순 멘션 ping 기능은 소스만 참고용으로 남기고 앱에 등록하지 않는다. DM 수신 확인 기능(`reference/dm`)은 등록되어 있으며, 태그 없는 DM에 수신 확인 답장을 보낸다.

이미지 기본값은 OpenRouter DeepSeek V4.1 Flash 1017이므로 배포에는 에이전트 키가 필요하다. 기존 OCI Vault의 `discord-bot` JSON 시크릿에 `agent_openrouter_key` 필드를 추가하면, ExternalSecret이 JSON 전체를 동기화하고 Deployment가 시크릿 전체를 마운트하므로 `/var/run/secrets/discord-bot/agent_openrouter_key` 파일이 생긴다. Kubernetes 매니페스트의 Secret 설정은 바꿀 필요가 없다. 키가 없으면 OpenRouter 모델이 목록에 나타나지 않아 시작 모델 선택이 실패한다. OpenRouter 키에는 사용 한도(credit limit)를 걸어 두는 것을 권장한다.
다른 시작 모델을 쓰려면 봇 실행 환경에 `OPENCODE_MODEL=제공자ID/모델ID`를 설정한다. 비워두면 **OpenCode가 선택하는 기본 모델**을 사용한다.
로컬 OpenCode와 배포 컨테이너는 설정·데이터 디렉터리가 별개다. 로컬에서 바꾼 모델·로그인·설정이 배포 서버로 자동 복사되지는 않는다.
무료 모델의 호출 제한은 각 제공자 정책을 따른다. OpenRouter `:free` 모델은 계정 전체 기준 분당 20회, 하루 50회(누적 충전 10크레딧 이상이면 1000회)로 제한된다. 봇에 모델 자동 전환이나 자동 충전 기능은 없다.

## Discord 권한

Discord Developer Portal의 Bot 설정에서 **Message Content Intent**를 켠다. 코드에는 Guild Messages와 Direct Messages 이벤트 구독이 이미 설정되어 있다.

지정 채널에서 봇 역할에 다음 권한을 준다.

- View Channel
- Send Messages
- Create Public Threads
- Send Messages in Threads
- Read Message History

에이전트는 채널 ID 설정 없이 모든 접근 가능한 서버 채널·스레드에서 동작한다. DM에서는 동작하지 않는다. 기존 기능에서 사용하는 admin 채널 설정은 별개다.
봇 이름을 바꿔도 ID로 멘션을 확인하므로 별도 변경은 필요 없다.

## 로컬 실행

이미 설치한 OpenCode 2를 사용한다. 아래 명령은 Discord에 실제 접속하므로 같은 토큰으로 배포 봇과 로컬 봇을 동시에 실행하지 않는다.

```sh
DISCORD_TOKEN_FILE=/절대/경로/봇토큰파일 \
AGENT_ENABLED=true \
AGENT_ONLY=true \
OPENCODE_DIRECTORY="$PWD" \
go run ./cmd/bot
```

이 명령으로 봇이 접근 가능한 모든 서버 채널·스레드에서 사용할 수 있다. 서버에서는 요청마다 봇을 멘션한다.

봇은 세션 연결과 대기열을 메모리에만 둔다. 로컬 OpenCode는 기존 사용자 데이터 디렉터리를 사용하므로 자체 DB·실행 로그는 남을 수 있지만, 봇은 재시작 뒤 이전 세션을 복구하지 않는다.
로컬 TUI를 닫아도 에이전트는 봇이 별도로 시작한 OpenCode 프로세스로 동작한다.

## 컨테이너 배포

Dockerfile에 Go 실행 파일, 빌드 시점의 **공식 최신 OpenCode v2**, Git, `dicoco` 소스가 포함되어 있다.
이미지 안의 소스는 root 소유이고 실행 사용자는 **UID 10001**이므로 에이전트가 원본 소스를 수정할 수 없다.
배포 워크플로는 빌드마다 공식 최신 버전 API를 조회하고 `OPENCODE_VERSION` 빌드 인자로 전달한다. 최신 버전이 그대로라면 설치 레이어를 재사용하고, 새 버전이면 새 바이너리를 설치한다.
컨테이너 실행 중 자동 업데이트는 하지 않으며 다음 이미지 빌드·배포 때 최신 버전이 적용된다.
`main` push 외에도 **매주 월요일 오전 9시(한국 시간)**에 같은 테스트·빌드·배포 흐름을 자동 실행한다. GitHub 스케줄 실행은 지연될 수 있다.
주간 실행은 커밋이 같아도 고유한 `SHA-weekly-실행ID-시도번호` 이미지 태그를 사용하여 GitOps 이미지 변경과 Argo CD 재배포가 실제로 일어나게 한다. 이 워크플로 변경이 기본 브랜치에 반영된 뒤부터 스케줄이 활성화된다.
이미지는 attestation(provenance·SBOM) 없이 단일 이미지 매니페스트로 푸시해 태그가 매니페스트를 직접 가리키게 한다. 목록(index) 형태로 올리면 내용이 같은 주간 재빌드가 태그 없는 기존 하위 매니페스트를 재사용하는데, 레지스트리 정리 정책이 그 매니페스트를 지우면 `manifest unknown`으로 이미지를 받지 못한다.
수동 로컬 이미지 빌드에서 최신 버전을 다시 받고 싶으면 `--no-cache-filter opencode`를 지정하거나, 최신 버전을 확인해 `--build-arg OPENCODE_VERSION=버전`을 지정한다.
Go API 연동은 OpenCode 2.1.4에서 실측 검증했고, 최신 버전의 API 변경에 따라 재검증이 필요할 수 있다.

기존 배포에 필요한 변경:

1. 이미지 빌드는 `AGENT_VARIANT=enabled`이다. 이미지가 `AGENT_ENABLED=true`를 기본으로 가지므로 GitOps에는 따로 설정하지 않는다. Vault에 `agent_openrouter_key`를 추가한다. 기존 기능도 사용할 경우 `AGENT_ONLY`는 설정하지 않는다. 에이전트의 채널 제한은 없으며 별도 채널 환경변수나 Secret이 필요 없다.
2. 기존 Discord 토큰 Secret 마운트를 유지한다.
3. **PVC는 만들지 않는다.** `/data`는 OpenCode가 실행 중 DB·캐시를 쓰는 컨테이너 내부 경로이며, 컨테이너 교체 때 사라져도 된다. 기본 이미지 설정대로라면 별도 마운트가 필요 없다. 배포에서 `readOnlyRootFilesystem: true`를 강제한다면 `/data`를 UID 10001이 쓸 수 있는 `emptyDir`로 제공한다.
4. 컨테이너 메모리 제한은 현재 `512Mi`이고 CPU 제한은 두지 않는다. 동시 분석은 한 건이지만 512Mi 안에서 항상 완료된다는 보장은 없으므로 450MiB 경고와 OOMKilled 여부를 확인하고, 자주 발생하면 제한을 올린다.
5. **replicas는 1개**로 유지한다. 인메모리 큐·세션 연결은 봇 인스턴스끼리 공유하지 않는다. 롤링 업데이트 시에도 같은 토큰의 두 인스턴스가 동시에 요청을 받지 않도록 `Recreate` 또는 이에 준하는 전략을 쓴다.
6. OpenCode 로컬 포트를 Service나 Ingress로 노출할 필요는 없다. Discord와 모델 제공자·웹 자료를 향한 아웃바운드 연결은 필요하다.

Kubernetes 에이전트 관련 설정 예시(기존 Deployment의 해당 항목에 병합):

```yaml
spec:
  replicas: 1
  strategy:
    type: Recreate
  template:
    spec:
      containers:
        - name: bot # 실제 기존 컨테이너 이름에 맞춤
          resources:
            limits:
              memory: 512Mi
          # 기존 토큰·다른 Secret 마운트는 유지. PVC는 추가하지 않음.
```

이 저장소의 배포 워크플로는 이미지를 빌드하고 외부 GitOps 저장소의 태그를 바꾼다.
Deployment 본문은 이 저장소에 없으므로 위 설정은 **외부 GitOps 저장소에서 따로 적용**해야 한다.
컨테이너 시작 시 별도 `opencode serve` 명령을 추가하지 않는다. Go 봇이 실행한다.

## 저장소 접근과 현재 범위

첫 대상은 이미지 빌드 시 포함한 `dicoco` 소스다. 실행 중 GitHub에서 최신 코드를 자동으로 pull하지 않으며, 새 이미지를 배포하면 소스도 바뀐다.
다른 저장소는 실행 환경에 준비하고 `OPENCODE_DIRECTORY`를 바꾸거나 그 경로에 읽기 전용으로 마운트한다.
GitHub 접근은 컨테이너에 설치한 **일반 `gh` CLI**를 OpenCode가 직접 실행하는 방식이다. 별도의 PR 처리기나 GitHub MCP는 없다.
조직은 코드에서 `wafflestudio`로 지정하므로 `github_org`나 Installation ID를 입력할 필요가 없다.

GitHub App ID와 키 파일이 모두 없으면 인증 연결을 생략한다. 하나만 있거나 파일이 잘못되면 시작 오류로 알린다.
둘 다 있으면 Go가 App JWT를 만들고 조직의 Installation ID를 자동 조회한 뒤, Contents 읽기·Pull requests 쓰기 권한의 짧은 수명 토큰을 발급한다.
`gh` 전용 임시 설정 파일(`hosts.yml`, 소유자만 읽기 가능)에 저장하고 만료 5분 전에 갱신한다. 원본 개인 키는 OpenCode에 프롬프트나 환경변수로 전달하지 않는다.
OpenCode에는 해당 디렉터리를 가리키는 `GH_CONFIG_DIR`을 전달한다. `gh`는 실행할 때마다 현재 토큰을 읽으므로 갱신 때 OpenCode를 재시작하지 않는다.
관리형 인증을 쓸 때는 외부 OpenCode URL 대신 같은 컨테이너에서 실행하는 기본 구성을 사용한다.

현재 준비한 Secret 배치:

```text
기존 OCI Vault → ExternalSecret → discord-bot Secret
  /var/run/secrets/discord-bot/github_app_id

kubectl로 생성한 dicoco-github-app Secret → GitOps Deployment 마운트
  /var/run/secrets/github-app/private-key.pem
```

App을 `wafflestudio`에 설치하고 대상 저장소에 접근 권한을 준다. App 권한은 Contents Read-only, Pull requests Read & write가 필요하다.
키 파일은 실제 PEM 줄바꿈을 가진 파일로 마운트한다. `github_private_key`를 Vault JSON 안에 추가할 필요는 없다.
토큰 갱신 로그에는 조직과 만료 시간만 남기며 개인 키·토큰·인증 응답 본문은 출력하지 않는다.

예시 요청:

```text
@봇 https://github.com/wafflestudio/REPO/pull/42 의 변경을 설명해줘
@봇 이 PR을 리뷰해서 GitHub에도 COMMENT 리뷰로 달아줘 https://github.com/wafflestudio/REPO/pull/42
@봇 REPO에서 로그인 처리 코드를 찾아줘
```

OpenCode가 `gh pr view`, `gh pr diff`, `gh api --method GET`으로 관련 자료를 읽고, 명시적으로 게시를 요청받으면 `gh pr review URL --comment --body ...`로 등록한다.
특정 줄에 댓글을 요청하면 diff의 파일·라인과 head SHA를 확인하고 `gh api --method POST repos/wafflestudio/REPO/pulls/NUMBER/comments`로 등록한다.
단순 코드 질문이나 PR 조사만으로는 GitHub에 게시하지 않도록 지침을 전달한다.

### 자동 PR 리뷰

`AGENT_PR_REVIEW=true`이고 에이전트가 켜져 있으면, 서버 채널에 `github.com/wafflestudio/REPO/pull/N` 링크가 올라올 때 멘션 없이도 자동 리뷰를 대기열에 넣고 원본 메시지에 👀 리액션을 단다.
결과는 **GitHub에만** 남기고 Discord에는 답하지 않는다. CodeRabbit 등 다른 리뷰 봇과 함께 쓰므로 요약·설명·스타일 제안은 쓰지 않는다.

- 열린 PR만 리뷰한다. closed·merged·draft PR은 아무것도 게시하지 않는다.
- 먼저 PR 설명과 커밋 메시지로 의도를 파악하고, 거기 적힌 의도적인 트레이드오프는 지적하지 않는다. 구현이 의도와 다르거나 기존 호출자·클라이언트를 깨는 변경(엔드포인트 이동·삭제, 요청·응답 형식 변경 등)만 다룬다.
- 머지 전에 고쳐야 할 버그·회귀·보안 문제만 최대 3개 COMMENT 리뷰 하나로 게시한다. 문제가 없으면 게시하지 않는다. 승인·변경 요청·줄 댓글은 하지 않는다.
- 리뷰 본문에는 `<!-- dicoco-auto-review -->` 표식을 넣고, 마지막 줄에 참고용 자동 리뷰임과 `OPENCODE_MODEL` 모델 ID(비어 있으면 생략), 리뷰한 커밋을 적는다. 같은 head SHA에 표식이 달린 리뷰가 이미 있으면 건너뛴다.
- 같은 PR 링크는 대기열에 넣은 뒤 1시간 동안 다시 넣지 않는다. 자동 리뷰는 대기·실행 합계 3건까지만 받는다.
- 멘션 요청이 자동 리뷰보다 먼저 처리된다. 봇을 멘션한 메시지나 DM, 봇·웹훅 메시지의 링크는 자동 리뷰하지 않는다.
- 자동 리뷰는 PR마다 새 OpenCode 세션에서 실행하고, 에이전트의 마지막 답변(최대 300자)과 실패는 서버 로그에만 남긴다.
커밋 SHA 고정·게시 전 재확인·중복 게시 확인은 에이전트에게 전달하는 지침이며, Go가 별도 PR 워크플로로 강제 검증하지 않는다.

각 OpenCode 세션은 명시한 `gh` 조회 명령과 REST GET을 허용한다. 배포 이미지의 `gh`는 실제 CLI 실행 전에 하위 명령과 옵션을 검사한다. alias·extension·인증 변경·브라우저/편집기 실행·파일 입력·임의 호스트·알 수 없는 옵션은 거부한다. COMMENT 리뷰·줄 댓글·승인은 유지하며, 리뷰는 전체 GitHub PR URL과 명시적인 `--comment` 또는 `--approve`, 댓글 본문은 `--body`를 사용한다. API 쓰기는 조직 PR의 줄 댓글 POST만 허용한다. 중복 메서드, 옵션 표기 변경, 경로 우회와 암묵적 POST도 검사한다. 직접 `gh api graphql`은 차단하며 REST 또는 `gh`의 조회·검색 명령을 사용한다. 일반 CLI가 내부적으로 사용하는 GraphQL은 유지된다.

검증기는 같은 컨테이너에서 명령을 실행할 때만 잠깐 동작하며 별도 서비스나 설정은 필요 없다. Docker 이미지의 검증된 `gh`와 OpenCode 허용 규칙을 함께 사용해야 한다. 로컬 설치의 일반 `gh`나 외부 OpenCode 서버에는 이 검증기가 자동 적용되지 않는다.
파일 읽기·glob·grep·웹 검색과 `rg`, `grep`, `cat`, `ls`, `jq`, `sort`, `head`, `tail` 등 조회·텍스트 처리 명령, Git 조회 명령을 허용한다. 이 명령들은 파이프로 조합할 수 있다. `sort`는 표준 입력에서 기본 정렬·`-r`·`-n`·`-nr`·`-rn`·`-u`와 `-k1`~`-k20` 뒤의 해당 옵션 조합을 허용한다. 파일 출력·외부 프로그램 실행 옵션은 허용하지 않는다. `git grep` 대신 `rg`/`grep`을 사용한다. GitHub 게시 요청 여부와 COMMENT 리뷰 정책은 에이전트 지침으로 전달한다. 수정·서브에이전트·MCP·프로젝트 밖 접근은 허용하지 않는다. 대상 코드를 실행해서 테스트하지는 않는다.
OpenCode의 셸 규칙은 명령의 글자만 비교하므로 리다이렉션, 변수, 환경변수 출력까지 막지는 못한다. 그래서 이미지에서는 셸 자체를 `cmd/agent-shell`로 바꿨다. 이 셸은 bash 문법을 직접 해석하며, 정해진 프로그램만 실행하고, 변수까지 풀린 실제 인자를 기준으로 `OPENCODE_DIRECTORY` 밖의 파일 접근과 모든 파일 쓰기(`/dev/null` 제외)를 거부하고, OpenRouter 키를 포함한 봇의 환경변수를 넘기지 않는다. 허용 프로그램은 `internal/shellguard`에 있으며, 새 명령을 허용하려면 OpenCode 규칙과 이 목록을 함께 고친다.
OpenCode의 도구 권한은 실행 시 검사되는 규칙이며 프롬프트와 별개다. 다만 셸 분석을 포함한 애플리케이션 권한이므로 OS 샌드박스와 같은 격리를 보장하지는 않는다.
웹 검색은 OpenCode와 해당 제공자의 실제 지원 상태에 따라 제한될 수 있다.
대상 코드에 없는 정보나 제공되지 않은 PR을 읽은 것처럼 답하지 않도록 지침을 전달한다.

임의의 외부 프로젝트 설정·플러그인을 격리해서 로딩하는 기능은 아직 없다. 처음에는 이 이미지에 포함한 소스 등 **신뢰하는 작업 디렉터리**만 사용한다.

## 대기열·장애 처리

OpenCode 세션은 별도의 유휴 만료 시간 없이 봇 실행 중 유지되며, 봇 재시작 때 연결을 초기화한다. 10분 제한은 대화 수명이 아니라 **요청 한 건의 분석 시간**이다.
봇은 Discord 스레드를 새로 만들지 않으며 기존 스레드의 자동 보관 설정도 바꾸지 않는다.

장기 기억이나 디스크 기반 봇 상태 복구는 없다. 대기열·세션 연결은 메모리에만 있고 업데이트·재시작 때 초기화한다.
디스코드의 스레드와 메시지는 디스코드에 그대로 남는다. 기존 스레드에서 **다시 멘션하면** 최근 대화를 읽어 새 세션을 만든다. 재시작 뒤 태그 없는 메시지만으로 이전 스레드 처리를 재개하지는 않는다.
OpenCode 중단 여부를 확인하지 못하면 추가 분석을 멈춰 동시 실행이 늘어나는 것을 막는다. 연결을 복구하고 봇을 재시작한다.

최근 256개 요청은 Discord 메시지 ID로 중복을 막는다. 멘션 요청에는 PR·커밋 단위 중복 검사가 없고, 자동 PR 리뷰는 위의 PR 링크·head SHA 기준으로 건너뛴다.
타임아웃·모델 오류·부분 응답은 실패로 구분하고 성공한 분석 결과처럼 보내지 않는다.
Discord 전송 실패는 `delivery_failed`로 기록하며 자동 재게시하지 않는다. Discord 메시지 삭제/수정과 오프라인 중의 누락 메시지 재수집은 지원하지 않는다.
오류는 디스코드에 간단히 안내하고, 요청 ID와 상세 오류·HTTP 상태는 서버 로그에 남긴다. 제공자가 구조화된 모델 오류를 반환하면 그 상태와 오류 메시지도 로그에 남긴다.

## 메모리 로그

Linux 컨테이너에서 **10초마다**, cgroup v2의 `memory.current` 또는 v1의 `memory.usage_in_bytes`를 읽는다.
사용량이 낮아도 **1분마다** 현재 사용량을 남긴다(첫 로그는 시작 후 약 10초 뒤).

```text
[memory] container_memory=354.2MiB source=cgroup_v2
```

**450MiB 이상이면 매 측정마다(10초 간격)** 다음 형태의 경고 로그를 남긴다.

```text
[memory] HIGH container_memory=461.3MiB threshold=450MiB source=cgroup_v2
```

여기에는 Go·OpenCode·자식 프로세스와 cgroup이 계산하는 파일 페이지 캐시가 포함된다. Go 힙 사용량만의 값이 아니다.
450MiB는 471,859,200바이트이고, 512Mi 제한의 약 88%다.
이 기능은 경고만 남기며 자동 중단·재시작·메모리 회수는 하지 않는다.
macOS 로컬 실행이나 cgroup 카운터가 없는 환경에서는 사용 불가 로그를 한 번 남기고 감시를 종료한다.

## 검증

```sh
go test ./...
go vet ./...
go build -o /tmp/dicoco ./cmd/bot
```

일반 테스트는 모델을 호출하지 않는다. 로컬 HTTP 가짜 서버와 가짜 Discord/에이전트로 요청 형식·멘션 필터·기존 스레드 호출·DM 차단·세션 분리·순차 처리·중복·타임아웃을 검증한다.

일반 테스트는 러너에 미리 설치된 `gh`에 의존하지 않는다. 실제 CLI가 생성한 인증 파일과 갱신 토큰을 읽는 호환성 검사는 필요할 때 별도로 실행한다(실제 GitHub 요청 없음):

```sh
DICOCO_GH_CLI_TEST=1 go test ./internal/githubauth -run TestGHConfigCLI -v -count=1
```

실제 OpenCode 연동을 직접 다시 검증하고 싶을 때만:

```sh
DICOCO_OPENCODE_LIVE_TEST=1 go test ./internal/opencode -run TestLiveOpenCode -v -count=1
```

이 테스트는 이미 설치한 OpenCode를 사용하고 모델에 임시 샘플 파일을 읽게 한다. 별도 프로그램 설치나 Docker 이미지 다운로드는 하지 않는다.
후속 대화와 실제 수정·셸 권한 거부를 확인한 뒤 테스트 세션·임시 파일·프로세스를 정리한다. Go 빌드 캐시와 OpenCode 실행 로그는 남을 수 있다.
