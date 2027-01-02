# 로컬 리뷰 계약 (rb-local)

- 대상: `reviewbot local start`, `local check`, `local report`
- 기준 코드: main be76652의 `cmd/reviewbot/`, `finding/`, `policy/`, `verify/`

## 목표

- 연결한 모델 제공자가 없어도(#4) push하기 전의 자기 커밋을 봇과 같은 프롬프트, 규칙, 검사로 리뷰함
- `reviewbot`은 모델을 부르지 않음. 모델에게 보낼 글을 파일로 내고, 사람이 쓰던 코딩 에이전트가 답을 파일로 씀
- 어떤 지적을 남기고 어떤 등급을 줄지는 봇과 같이 규칙 코드가 정함

참고한 것: alibaba/open-code-review의 위임 모드[1]. CLI가 대상과 규칙을 고르고 리뷰는 쓰던 에이전트가 하는 나눔만 가져오고 코드는 옮기지 않음. 그쪽 절차에는 에이전트가 낸 지적을 CLI로 다시 검사하는 단계가 없고, 여기서는 줄 범위 검사와 근거 대조를 거침.

## 흐름

```
start  ─ finder.md ───→ 에이전트 1 ─ findings.json ─→ check
check  ─ verify-<id>.md → 에이전트 2 ─ verify-<id>.json → report ─ review.md, result.json
```

| 파일 | 쓰는 쪽 | 내용 |
|---|---|---|
| `meta.json`, `rules.json`, `review.diff`, `test.json` | `start` | `context`와 같은 형식. `meta.json`의 `pr`은 0이라 `plan`이 받지 않음. 로컬 결과를 PR에 게시하는 길은 없음 |
| `finder.md` | `start` | `prompts/finder.md`와 `analyze`가 보내는 입력. 글자까지 같음 |
| `findings.json` | 에이전트 1 | `finder.md`가 정한 JSON |
| `verify-<id>.md` | `check` | `prompts/verifier.md`와 `verify`가 보내는 입력. 심각도, 분류, 확신, diff는 없음 |
| `verify-<id>.json` | 에이전트 2 | `verifier.md`가 정한 JSON. 없어도 됨 |
| `review.md`, `result.json` | `report` | 사람이 읽는 결과와 `plan`과 같은 형식의 판정 |

- 요청이 봇의 입력과 같아야 로컬에서 본 품질을 봇의 것으로 견줄 수 있음
- 에이전트 2는 지적을 내지 않은 새 세션이어야 함. `reviewbot`은 세션이 다른지 알 수 없음
- `check`는 버린 지적의 순서와 이유 코드를 냄. 고쳐서 다시 낼 수 있고, 다시 부르면 앞의 요청을 지움. 지적의 경로, 줄, 본문이 바뀌면 id가 바뀌어 앞의 답이 붙지 않음
- `report`는 확인 답이 없거나 형식이 틀린 지적을 미검증으로 두고 질문으로 적음

## 정한 것

| 정한 것 | 까닭 |
|---|---|
| 자기 커밋만 받음. base에 없는 커밋 가운데 작성자 이메일이 `user.email`과 다른 것이 하나라도 있으면 거절 | analyze job의 모델은 도구가 없지만 로컬 에이전트는 파일을 고치고 명령을 실행할 수 있음. 남이 쓴 diff의 지시를 그런 에이전트에게 읽히지 않음. 끄는 플래그는 두지 않음 |
| 커밋한 변경만 봄 | 확인할 때 head 커밋의 파일을 객체에서 읽음. 커밋하지 않은 변경이 있으면 알림 |
| `--test-log`는 작업 폴더가 `--head`와 같을 때만 받음 | 다른 코드에서 돌린 로그로 「테스트로 확인」이나 반증이 나오지 않게 함 |
| 입력이 `finder.max_input_bytes`를 넘으면 실패. 나눠 내지 않음 | `analyze`와 같음. 일부만 본 결과를 전체 리뷰로 읽지 않음 |
| `record.Span`을 남기지 않음 | 모델, 토큰, 비용을 알 수 없고 봇의 실행이 아님. 봇의 실행 수와 비용에 섞이지 않음 |

## 막지 못하는 것

- 작성자 이메일은 꾸밀 수 있음. 실수로 남의 브랜치를 여는 것만 막음
- 자기 커밋에 붙여 넣은 남의 글의 지시
- 로그가 이 커밋에서 돌린 것인지. 작업 폴더가 지금 깨끗한지만 봄
- 에이전트가 `finder.md`를 끝까지 읽었는지. 답에서는 알 수 없음
- 에이전트가 입력 밖의 파일을 읽는 것. 봇의 모델은 입력만 보므로 결과가 다를 수 있음

## 확인

- 단위 테스트: `cmd/reviewbot/local_test.go`. 답은 손으로 쓴 것

## 참고

1. https://github.com/alibaba/open-code-review/blob/main/skills/open-code-review-delegate/SKILL.md (Apache-2.0, 2027-01-02 읽음)
