# Dicoco

디스코드 Bot 레포

배포 이미지에는 두 에이전트가 들어 있습니다. 운영팀 채널에 상주하는 에이전트는 [운영팀 에이전트 안내](docs/ops-agent.md), 코드와 PR을 조사하는 OpenCode 에이전트는 [OpenCode 에이전트 안내](docs/agent.md)를 참고하세요. OpenCode는 지금 운영팀 에이전트가 맡긴 질문만 처리하고, 다른 채널의 멘션에는 답하지 않습니다(`AGENT_MENTIONS=false`). `docker build`의 기본 이미지에는 둘 다 꺼져 있습니다.

## Requirements

- Go 1.27.1
- Discord bot token

Discord Developer Portal에서 봇의 **Message Content Intent**를 활성화해야 합니다.
`!사다리 @역할`로 접속하지 않은 역할 구성원까지 조회하려면 **Server Members Intent**도 활성화해야 합니다.

## Project structure

```text
cmd/
├── bot/                    봇 실행 진입점
├── ops-reminder/           운영팀 TODO 리마인더 (Cron에서 한 번 실행)
├── agent-shell/            OpenCode가 명령을 실행하는 제한된 셸
└── gh/                     허용한 명령만 통과시키는 GitHub CLI 래퍼
internal/
├── app/                    설정, 기능 등록, 실행 및 종료 흐름
├── config/                 환경변수와 시크릿 파일 설정 로딩
├── discord/                discordgo 세션 클라이언트와 공용 Discord 기능
├── feature/                서로 독립적인 봇 기능 (아래 표)
├── harness/, llm/          운영팀 에이전트의 모델·도구 반복 실행과 OpenRouter 호출
├── notion/, cloudkv/       운영팀 에이전트의 노션 조회와 기억 저장소
├── opencode/, shellguard/  OpenCode 실행과 셸 제한
├── githubauth/, ghguard/   GitHub App 인증과 gh 명령 제한
└── monitor/                컨테이너 메모리 기록
docs/                       운영 안내
```

| `internal/feature/` | 하는 일 | 상태 |
|---|---|---|
| `opsagent` | 운영팀 채널에 상주하는 에이전트 | 배포 이미지에서 사용 |
| `agent` | 멘션으로 부르는 OpenCode 에이전트와 PR 자동 리뷰 | 꺼짐 (`AGENT_MENTIONS`, `AGENT_PR_REVIEW`로 켬) |
| `ladder` | `!사다리 @역할` 추첨 | 사용 |
| `scratch` | `!긁기` 복권 | 사용 |
| `emoji/tada` | 🎉 리액션에 이모지 추가 | 사용 |
| `admin/notion` | 공지 채널 메시지를 n8n으로 전달 | 사용 |
| `reference/dm` | DM 수신 확인 답장 | 사용 |
| `reference/github_pr` | 메시지의 PR 링크 감지 | 사용 |
| `reference/onreaction` | 지정한 메시지의 ✅ 리액션 처리 | 사용 |
| `opsreminder` | `cmd/ops-reminder`의 로직 | 봇과 별도로 실행 |
| `waffle` | 와플 리액션 랭킹 | 꺼짐 (`app.go`의 `waffleEnabled`) |
| `reference/ping`, `reference/box`, `reference/waffle`, `deprecated/draw` | 참고용 또는 예전 구현 | 등록하지 않음 |

## Structure (기능 하나가 동작하는 흐름)

`emoji/tada`를 예로 든 흐름입니다. 새 기능은 `internal/feature`에 패키지를 만들고 `Register`를 구현한 뒤 `internal/app/app.go`에 등록합니다.

```text
cmd/bot/main.go (main)
  -> internal/app/app.go (app.Run)
       ├─> internal/config/config.go (config.Load) : 봇 토큰과 설정 로드
       ├─> internal/discord/client.go (discord.NewClient) : Intents 설정 및 세션 생성
       ├─> internal/feature/emoji/tada/tada.go (tada.New / Register) : onReactionAdd 핸들러 등록
       └─> internal/discord/client.go (discordClient.Open) : 디스코드 웹소켓 연결 시작

  [ 유저가 메시지에 🎉 리액션 추가 ]

  -> Discord Gateway (WebSocket) : MESSAGE_REACTION_ADD 이벤트 발행
  -> internal/feature/emoji/tada/tada.go (onReactionAdd) : 🎉 확인 후 이모지 추가
```

## 운영팀 TODO 리마인더

`cmd/ops-reminder`는 Cron에서 한 번 실행하고 종료하는 명령입니다. 기본 `-mode daily`는 회의 날짜 탐색, 다음 회의록 TODO 작성, Discord 근거로 완료 상태 갱신, 회의·마감 전날 알림을 순서대로 실행합니다. `-mode notion-sync`는 다음 회의록 TODO 생성까지만 실행합니다. `-send`가 없으면 쓰기 없는 미리보기입니다. 운영 스케줄은 매일 10:00 KST를 예정하며 아직 배포되지 않았습니다. 판정·발송 기준은 [운영팀 TODO 일일 파이프라인](docs/ops-todo-reminder.md)에 정리되어 있습니다.
