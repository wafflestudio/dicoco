# 운영팀 에이전트 운영 안내

운영팀 채널에 상주하는 에이전트다. 멘션이 없어도 모든 메시지를 읽고, 기본은 관전이다. 노션 등을 스스로 찾아보고, 꼭 필요할 때만 말한다. 다른 채널의 멘션 기반 [OpenCode 에이전트](agent.md)와는 별개의 기능이며, OpenCode 대신 이 저장소의 하네스(`internal/harness`)로 OpenRouter 모델을 직접 호출한다.

## 동작

- 범위는 `admin_2026_channel_id` 채널과 그 스레드다. 이 범위의 멘션은 OpenCode 에이전트가 아니라 이 에이전트가 받는다.
- 부르지 않은 대화에는 20초 동안 새 메시지가 없을 때까지(최대 1분) 기다렸다가, 모인 메시지를 한 번에 모델에 보낸다. 봇을 부르거나 DM이거나 봇이 말한 지 3분 안이면 바로 시작한다. 모델은 도구로 조사한 뒤 `say`(말하기) 또는 `pass`(침묵)로 턴을 끝낸다. 그냥 쓴 글은 채널에 올라가지 않는다.
- 부르지 않은 대화에서는 모두에게 한 질문에 답이 없을 때와 중대한 오류가 있을 때만 말한다. 말이 필요 없으면 이모지만 단다. 기본 이모지와 코드의 `serverEmojis`에 있는 서버 이모지 중에서 봇이 고른다. 투표, 인원수, 완료 표시로 쓰이는 👍 👎 ✅ 숫자 이모지와 `Done`은 달 수 없다(`blockedEmojis`).
- 봇을 멘션하거나 봇의 말에 답장하면 반드시 답한다. 찾지 못했으면 어디까지 봤는지 말한다. 고맙다는 말처럼 묻거나 부탁한 것이 없으면 이모지로 끝낼 수 있다.
- 조사 중에 온 메시지는 다음 모델 호출 전에 전달한다. 말하기 직전에 새 메시지가 있으면 한 번 다시 확인한다.
- 채널과 스레드마다 대화가 분리되고 동시에 두 곳까지 처리한다. 한 턴은 최대 30단계, 8분이다.
- `!`로 시작하는 명령은 무시한다. DM은 `discord_test_user`로 지정한 한 사람의 것만 받고, 모든 메시지에 답한다. 따라서 스스로 끼어들지 판단하는 것과 👎 피드백은 DM으로 시험할 수 없다. DM과 채널의 대화는 분리되지만 기억은 함께 쓴다. 다른 봇의 메시지는 문맥으로만 쓴다.
- 답변은 누구도 핑하지 않는다. 예약 알림만 부탁한 사람을 핑한다.
- 봇을 불러 "금요일에 다시 알려줘"처럼 부탁하면 그 시간에 부탁한 메시지에 답장으로 알린다. 시각이 없으면 오전 10시다. 30초마다 코드가 확인하며, 보낼 때만 모델이 상황을 보고 문장을 쓴다. 모델이 실패하면 저장한 내용을 그대로 보낸다. 꺼져 있던 동안의 알림은 켜진 뒤에 보내고, 전송이 계속 실패하면 예정 시각에서 하루가 지난 뒤 지운다. 반복 예약은 없다. 최대 50개, 1년 뒤까지다.
- `@봇 /new`는 그곳의 대화 맥락과 요약을 비운다. 기억은 남는다.
- 봇 메시지에 👎를 달면 앞뒤 대화를 보고 이유를 짐작해, 다음에 어떻게 할지를 기억한다. 부르지 않은 대화였다면 보통 필요 없는 끼어들기로 본다. 채널에는 말하지 않으며, 메시지마다 한 번만 한다. 이유를 말로 알려 주면 짐작 대신 그 말을 기억한다.
- 한 메시지에 `jjang`, `blobimfine`, `blobqq`, `thx` 중 하나를 두 명 이상 달면 봇도 같은 이모지를 단다. 모델을 부르지 않는다. 대상은 코드의 `joinedEmojis`다. 참석 여부처럼 사람 수를 세는 👍나 TODO 완료 표시인 `Done`은 넣지 않는다.

끼어드는 기준, 말투, 찾는 방법은 [prompt.md](../internal/feature/opsagent/prompt.md)에 있다. 쓰면서 조정할 곳은 대부분 이 파일이며, 수정하면 다음 배포부터 적용된다.

## 도구

| 도구 | 하는 일 |
|---|---|
| `notion_search` | 제목으로 페이지·데이터베이스 찾기. Notion API는 본문 검색을 지원하지 않는다. |
| `notion_list` | 데이터베이스를 기간으로 나열 (예: 이번 달 회의록) |
| `notion_find` | 기간 안의 페이지 본문을 모두 읽어 단어 찾기. 읽은·빈·실패한 페이지 수를 함께 알려 "없다"의 범위를 분명히 한다. 한 번에 최대 40개. |
| `notion_read` | 페이지 전체 읽기 |
| `notion_create_page`, `notion_append`, `notion_update_block`, `notion_update_properties` | 노션 쓰기. `OPS_AGENT_NOTION_WRITE=true`일 때만 있다. 채널에서 요청하거나 동의했을 때만 쓰도록 지시한다([prompt_write.md](../internal/feature/opsagent/prompt_write.md)). |
| `discord_channels` | 봇이 읽을 수 있는 채널과 활성 스레드 목록 |
| `discord_search` | 봇이 읽을 수 있는 서버 전체 메시지를 단어·기간으로 검색 |
| `discord_read` | 같은 서버의 채널·스레드 메시지 읽기 |
| `remember`, `forget` | 재시작 뒤에도 남는 기억. 나중에 쓸모 있겠다고 판단하면 시키지 않아도 저장한다. 50개를 넘으면 자동으로 정리한다. |
| `remind`, `reminders` | 알림 예약, 목록과 취소. 예약과 취소는 봇을 직접 부른 메시지로만 할 수 있다. DM에서 한 예약은 채널의 목록에 나오지 않는다. |
| `github_read` | 봇을 직접 부른 대화에서만 조회한다. 도구는 항상 보이지만 부르지 않았으면 코드가 거절한다. 모델은 사용자가 저장소 이름이나 링크를 제시하고 GitHub 조회를 명시적으로 요청한 경우에만 사용한다. 일반적인 진행 상황 질문이나 단순한 프로젝트 언급에는 사용하지 않는다. wafflestudio 저장소의 커밋 수·목록과 PR 목록을 읽을 수 있다. 목록은 페이지당 20개다. 커밋은 기본 브랜치 또는 지정한 브랜치에서 작성자 로그인과 기간으로 필터링한다. |
| `ask_code_agent` | 코드·PR 질문을 OpenCode 에이전트에 맡기기. 봇을 직접 부른 대화가 아니면 GitHub에 게시할 수 없는 세션을 쓴다. `AGENT_ENABLED=true`일 때만 있다. 현재 `ops-only` 배포에서는 제공하지 않는다. |

Discord 도구의 범위는 봇의 채널 권한이 정한다. 봇이 볼 수 있는 비공개 채널의 내용도 운영팀 채널의 답변에 쓰일 수 있으므로, 보이면 안 되는 채널에서는 봇의 `채널 보기` 권한을 뺀다. 메시지가 왔을 때 필요하면 찾아보며, 주기적으로 다른 채널을 읽지는 않는다.

GitHub 조회는 기존 GitHub App의 `github_app_id`와 `/var/run/secrets/github-app/private-key.pem`을 사용한다. 경로는 `GITHUB_APP_ID_FILE`, `GITHUB_APP_PRIVATE_KEY_FILE`로 바꿀 수 있다. 둘 다 없으면 도구를 등록하지 않는다. 운영팀 채널과 허용된 DM에서 앱이 접근할 수 있는 비공개 저장소의 활동도 조회할 수 있다. 설치 토큰은 Contents, Pull requests, Metadata 읽기만 요청한다. 토큰은 메모리에 캐시하며 만료 5분 전부터 다음 조회 때 갱신한다.

노션은 기본으로 읽기만 한다. 쓰기를 켜려면 `OPS_AGENT_NOTION_WRITE=true`를 넣고 노션 연동에도 콘텐츠 입력·업데이트 권한을 준다. 켜도 페이지를 삭제·보관·이동하는 기능은 없다. "요청했을 때만 쓴다"는 코드가 아니라 프롬프트의 규칙이므로, 수정하면 안 되는 페이지는 연동에 공유하지 않거나 `agent_notion_token`으로 권한이 좁은 연동을 따로 쓴다.

## 설정

| 환경변수 | 기본값 | 설명 |
|---|---|---|
| `OPS_AGENT_ENABLED` | `false` (`ops-only`와 `enabled` 이미지는 `true`) | 이 기능을 켠다. |
| `OPS_AGENT_CHANNEL_ID` | `admin_2026_channel_id` 파일 | 다른 채널에서 시험할 때 지정한다. |
| `OPS_AGENT_MODEL` | `~deepseek/deepseek-flash-latest` | OpenRouter 모델 ID. 도구 호출을 지원해야 한다. 이 별칭은 최신 DeepSeek Flash를 가리킨다. 요청을 처리하는 업체는 OpenRouter가 고르므로 데이터 보관 정책은 OpenRouter 계정 설정에서 제한한다. `~anthropic/claude-haiku-latest`로 바꿀 수도 있으며, Anthropic 모델에는 프롬프트 캐시를 요청한다. |
| `OPS_AGENT_DM_ONLY` | `false` | 시험 모드. 운영팀 채널에는 답하지 않고 지정한 사람의 DM에서만 답한다. 사용자 ID가 없으면 채널로 넘어가지 않고 이 기능을 끈다. |
| `OPS_AGENT_DM_USER_ID` | `discord_test_user` 파일 | 운영팀 채널과 함께 DM으로도 답할 사람의 Discord 사용자 ID. 없거나 잘못되면 DM에는 답하지 않는다. |
| `OPS_AGENT_NOTION_WRITE` | `false` | 노션에 쓰는 도구를 켠다. |
| `NOTION_MEETING_DATA_SOURCE_ID` | 없음 | 회의록 데이터베이스의 ID 또는 데이터 소스 ID. TODO 리마인더와 같은 값이다. 없으면 에이전트가 제목으로 찾아 기억한다. |
| `OPS_AGENT_SECRET_DIRECTORY` | `/var/run/secrets/discord-bot` | 아래 파일이 있는 디렉터리 |

| Secret 파일 | 필수 | 설명 |
|---|---|---|
| `admin_2026_channel_id` | 예 (`OPS_AGENT_CHANNEL_ID`가 없을 때) | 기존 운영팀 채널 ID |
| `discord_test_user` | 시험 모드에서만 | DM으로 답할 사람의 Discord 사용자 ID(숫자) |
| `agent_openrouter_key` | 예 | 기존 에이전트용 OpenRouter 키 |
| `agent_notion_token` 또는 `notion_token` | 예 | 앞의 것이 있으면 우선한다. 연동에 읽을 페이지를 공유해야 하고, 쓰려면 콘텐츠 입력·업데이트 권한이 필요하다. |
| `cloudflare_account_id`, `cloudflare_kv_namespace_id`, `cloudflare_kv_token` | 아니요 | 기억 저장소. 셋을 함께 넣는다. 토큰 권한은 해당 계정의 `Workers KV Storage: Edit`이다. |

모두 기존 Vault의 `discord-bot` JSON 시크릿에 필드를 추가하면 마운트된다. 필수 값이 없거나 Cloudflare 값이 일부만 있으면 이유를 `[opsagent] disabled`로 로그에 남기고 이 기능만 끈 채 봇을 시작한다. 이때 운영팀 채널의 멘션은 `AGENT_MENTIONS=true`일 때만 OpenCode 에이전트가 처리한다.

Cloudflare 값이 셋 다 없으면 기억을 메모리에만 두고 재시작 때 잃는다. 에이전트는 기억할 때 이 사실을 안내받는다.

## 저장과 외부 전송

- KV 키는 `ops/memory`(기억과 피드백), `ops/summary/<채널 ID>`(긴 대화의 요약), `ops/reminders`(예약 시간, 부탁한 사람과 메시지의 ID, 짧은 내용)다. 대화가 약 4만 토큰을 넘으면 요약으로 바꾸고, 최근 Discord 메시지 20개는 원문으로 남긴다.
- 재시작하면 저장된 요약과 최근 Discord 메시지 50개로 대화를 이어 간다. 재시작하는 동안 온 메시지에는 스스로 답하지 않는다.
- 기억이 피드백을 합쳐 50개를 넘으면 턴이 끝난 뒤 모델이 비슷한 것을 합치고 지난 것을 지워 30개쯤으로 줄인다(`memory.go`의 `tidyAbove`, `tidyTo`). 정리 직전 목록은 `ops/memory/backup`에 한 벌 남는다. 되돌리려면 그 값을 `ops/memory`에 넣고 봇을 재시작한다.
- OpenRouter 사용 내역에는 `dicoco`라는 비공개 앱으로 표시된다(`internal/llm`). TODO 리마인더와 OpenCode의 사용량은 이 이름에 포함되지 않는다.
- KV를 읽지 못한 동안에는 기억을 저장하지 않는다. 읽기 실패가 기존 기억을 덮어쓰지 않게 하기 위해서다.
- **운영팀 채널의 모든 대화**와 지정한 사람의 DM, 조회한 노션 내용, 다른 채널에서 찾아본 메시지가 OpenRouter와 모델 제공자에게 전송된다. 요약과 기억은 Cloudflare에 저장된다.
- 로그에는 채널 ID, 사용한 도구 이름, 토큰 수, 비용만 남긴다. 메시지와 노션 내용은 남기지 않는다.

## 끄기

배포 환경변수에 `OPS_AGENT_ENABLED=false`를 넣는다. 급할 때는 봇 역할에서 그 채널의 메시지 전송 권한을 빼면 된다. 비용은 턴마다 `[opsagent] ... cost=$`로, 마지막 요청에서 캐시로 읽은 토큰 수는 `cached_tokens`로 기록되며, OpenRouter 키에 사용 한도를 걸어 두는 것을 권장한다.

## 검증

`go test ./...`는 가짜 모델·노션·Discord로 끼어들기, 침묵, 멘션 응답, 조사 중 새 메시지, 기간별 회의록 탐색, 기억 복구, 쓰기 재시도를 확인한다. 실제 모델이 적절한 때에 끼어드는지는 테스트로 확인할 수 없으므로 채널에서 보며 `prompt.md`를 조정한다.
